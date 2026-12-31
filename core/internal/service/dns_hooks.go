package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// DNSHooks registers event handlers that auto-manage DNS records.
type DNSHooks struct {
	dnsZones   *repo.DnsZoneRepo
	dnsRecords *repo.DnsRecordRepo
	domains    *repo.DomainRepo
	nodes      *repo.NodeRepo
	accounts   *repo.AccountRepo
	events     *EventDispatcher
	// zoneCreator is the only path that creates zones.
	zoneCreator *ZoneCreator

	// mailDNS publishes the canonical mail-stack records
	// (mail.<domain> A, MX, SPF, DMARC, and DKIM once the agent
	// has the key) for a domain. Set after construction via
	// WithMailDNS — circular-dep with the AgentPushHooks +
	// MailDNSAutoConfig wiring means we can't pass it through
	// the constructor.
	mailDNS *MailDNSAutoConfig

	// caa publishes the panel's CAA records in every zone it creates.
	caa *CAAService
}

// WithMailDNS attaches a MailDNSAutoConfig so onDomainCreated can
// publish mail records (MX/SPF/DMARC + mail.<domain> A) right when
// the domain is added, rather than waiting for the first email
// account to trigger them. DKIM is filled in later when an email
// account is created and the agent generates the key — this entry
// uses the no-DKIM-wait variant so we don't block the create RPC
// for ten seconds on a key that won't appear yet.
func (h *DNSHooks) WithMailDNS(m *MailDNSAutoConfig) { h.mailDNS = m }

// WithCAA attaches the CAA service so new zones get the panel's CAA
// records with their default records.
func (h *DNSHooks) WithCAA(c *CAAService) { h.caa = c }

func RegisterDNSHooks(d *EventDispatcher, dnsZones *repo.DnsZoneRepo, dnsRecords *repo.DnsRecordRepo, domains *repo.DomainRepo, nodes *repo.NodeRepo, accounts *repo.AccountRepo, zoneCreator *ZoneCreator) *DNSHooks {
	h := &DNSHooks{dnsZones: dnsZones, dnsRecords: dnsRecords, domains: domains, nodes: nodes, accounts: accounts, events: d, zoneCreator: zoneCreator}

	d.On(EventDomainCreated, h.onDomainCreated)
	d.On(EventDomainDeleted, h.onDomainDeleted)
	d.On(EventSubdomainCreated, h.resourceHandler(h.onSubdomainCreated))
	d.On(EventSubdomainDeleted, h.resourceHandler(h.onSubdomainDeleted))
	d.On(EventAccountCreated, h.onAccountCreated)
	// Address records follow the account's node only when the node
	// actually changes: (a) an account created with no node gets one
	// later via PUT /admin/accounts/{id}, (b) an account is moved or
	// migrated to another node. Other account edits (runtime, php.ini,
	// spam policy, plan) never reach DNS.
	d.On(EventAccountNodeChanged, h.onAccountNodeChanged)
	// The same pass follows the dedicated addresses an account gains or
	// releases on its node.
	d.On(EventAccountAddressChanged, h.onAccountNodeChanged)
	// A domain's MTA-STS mode change re-runs the mail-DNS reconcile so
	// the _mta-sts TXT id + host records are republished (or retracted
	// when set to none) to match the new policy.
	d.On(EventDomainMailPolicyChanged, h.onDomainMailPolicyChanged)
	d.On(EventFleetNameserversSet, h.onFleetNameserversSet)

	return h
}

// onFleetNameserversSet backfills the zones of domains created while the
// fleet nameservers were unset.
func (h *DNSHooks) onFleetNameserversSet(ctx context.Context, _ Event) {
	if err := h.BackfillZones(ctx); err != nil {
		slog.Warn("dns hooks: zone backfill failed", "error", err)
	}
}

// BackfillZones gives every live domain without a DNS zone what the
// domain-created hook would have made: the zone, the default address and
// mail records, plus its live subdomains' default addresses, then a
// DomainDnsChanged push. A domain only lacks a zone
// when it was created while the fleet nameservers were unset. Concurrent
// runs are safe: zone creation and the default records are idempotent,
// so an overlapping run at most pushes the same zone twice.
func (h *DNSHooks) BackfillZones(ctx context.Context) error {
	domains, err := h.domains.ListWithoutZone(ctx)
	if err != nil {
		return err
	}
	for i := range domains {
		d := &domains[i]
		if !h.seedDomain(ctx, d.AccountID, d, h.accountNodeID(ctx, d.AccountID)) {
			continue
		}
		// List after creating the zone: a concurrent subdomain creation
		// either appears here or finds the zone in its own creation hook.
		subdomains, err := h.domains.ListSubdomains(ctx, d.ID)
		if err != nil {
			return fmt.Errorf("list subdomains for DNS backfill of %s: %w", d.ID, err)
		}
		for j := range subdomains {
			// Reuse the guarded hook so deletion or name reuse while this
			// pass waits cannot resurrect a removed subdomain's address.
			h.resourceHandler(func(ctx context.Context, e Event) {
				h.seedSubdomain(ctx, e)
			})(ctx, Event{
				Type: EventSubdomainCreated, AccountID: d.AccountID, Subdomain: &subdomains[j],
			})
		}
		h.emitDnsChanged(ctx, d.AccountID, d.ID)
	}
	return nil
}

// onDomainMailPolicyChanged re-runs the mail-DNS auto-config for a
// domain whose MTA-STS mode changed. Enabling or changing a live
// policy needs the agent's mail IPs, but disabling the policy must
// retract already-published DNS records even when the tenant is
// currently unplaced or the agent is unavailable.
func (h *DNSHooks) onDomainMailPolicyChanged(ctx context.Context, e Event) {
	if e.Domain == nil || h.mailDNS == nil {
		return
	}
	if models.NormalizeMTASTSMode(e.Domain.MTASTSMode) == models.MTASTSModeNone ||
		strings.EqualFold(strings.TrimSpace(e.Domain.MailRouting), models.DomainMailRoutingRemote) {
		h.dispatchMTASTSDisable(e.AccountID, e.Domain.ID)
		return
	}
	acct, err := h.accounts.FindByID(ctx, e.AccountID)
	if err != nil || acct == nil || acct.NodeID == nil {
		return
	}
	h.dispatchMailDNSSeed(ctx, e.AccountID, e.Domain.ID, *acct.NodeID)
}

// onAccountCreated creates the DNS zone + default records for the main domain.
// Mirrors onDomainCreated so the main domain receives the same mail-stack
// records (MX/SPF/DMARC + mail.<domain> A, with DKIM filled in later) as
// any subsequent addon domain — without this the operator sees A + NS
// only after admin-side account creation and has to manually trigger the
// mail-DNS reconcile.
func (h *DNSHooks) onAccountCreated(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	nodeID := uuid.Nil
	if e.NodeID != nil {
		nodeID = *e.NodeID
	}
	h.seedDomain(ctx, e.AccountID, e.Domain, nodeID)
}

// seedDomain creates the domain's zone with the panel's CAA records, adds
// the default @ and www A records for nodeID's address and starts the
// mail-DNS seed. An unplaced account (uuid.Nil) gets the zone and CAA
// records only; onAccountNodeChanged fills in the rest once a node is
// assigned. A static site's zone gets the CAA records only:
// EnableStaticZone writes its addresses, and a replay of the domain's
// creation must not add a name the site lacks or restore a record the
// customer deleted. It reports whether the zone exists.
func (h *DNSHooks) seedDomain(ctx context.Context, accountID uuid.UUID, domain *models.Domain, nodeID uuid.UUID) bool {
	zone := h.ensureZone(ctx, domain)
	if zone == nil {
		return false
	}
	if h.caa != nil {
		if _, _, err := h.caa.Reconcile(ctx, zone.ID); err != nil {
			recordPushError(ctx, err)
			slog.Warn("dns hooks: CAA records failed", "zone_id", zone.ID, "error", err)
		}
	}
	if nodeID == uuid.Nil {
		return true
	}
	account, err := h.accounts.FindByID(ctx, accountID)
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: account lookup failed, no default addresses", "account_id", accountID, "error", err)
		return true
	}
	if account != nil && account.Kind == models.KindStatic {
		return true
	}
	addrs := h.accountAddresses(ctx, accountID, nodeID)
	if addrs.v4 == "" {
		return true
	}
	h.ensureDefaultAddresses(ctx, zone.ID, domain.Name, "@", addrs)
	h.ensureDefaultAddresses(ctx, zone.ID, domain.Name, "www", addrs)
	if err := h.dnsZones.IncrementSerial(ctx, zone.ID); err != nil {
		// Serial bump failure is recoverable (next full-state sync
		// re-derives the right serial), but the AgentPushHooks fires
		// right after this and would otherwise push records with a
		// stale serial silently. Log loudly so divergence is visible.
		slog.Warn("dns hooks: IncrementSerial failed; agent may receive records with stale serial",
			"zone_id", zone.ID, "error", err)
	}
	if h.mailDNS != nil {
		h.dispatchMailDNSSeed(ctx, accountID, domain.ID, nodeID)
	}
	return true
}

// dispatchMailDNSSeed runs the mail-stack auto-config off the request
// goroutine. EnsureForDomainNoDKIMWait reads the zone+domain rows via
// its own context and emits EventDomainDnsChanged on completion, which
// AgentPushHooks then propagates to the owning agent. The detached
// context with an explicit 30s timeout is intentional so the reconcile
// outlives the HTTP request that triggered it. CLI callers using
// SynchronousAgentPushes wait and collect failures before exiting.
func (h *DNSHooks) dispatchMailDNSSeed(ctx context.Context, accountID, domainID, nodeID uuid.UUID) {
	if _, synchronous := ctx.Value(pushErrorsKey{}).(*pushErrors); synchronous {
		err := h.mailDNS.EnsureForDomainNoDKIMWait(ctx, accountID, domainID, nodeID)
		recordPushError(ctx, err)
		return
	}
	mailDNS := h.mailDNS
	go func() { // #nosec G118 -- intentional detach from request ctx; see comment above
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := mailDNS.EnsureForDomainNoDKIMWait(bg, accountID, domainID, nodeID); err != nil {
			slog.Warn("dns hooks: mail dns auto-config failed",
				"account_id", accountID, "domain_id", domainID, "error", err)
		}
	}()
}

func (h *DNSHooks) dispatchMTASTSDisable(accountID, domainID uuid.UUID) {
	mailDNS := h.mailDNS
	go func() { // #nosec G118 -- intentional detach from request ctx; see dispatchMailDNSSeed.
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := mailDNS.disableMTASTSForDomain(bg, accountID, domainID); err != nil {
			slog.Warn("dns hooks: mta-sts disable reconcile failed",
				"account_id", accountID, "domain_id", domainID, "error", err)
		}
	}()
}

// onDomainCreated creates the DNS zone + default A records and
// (asynchronously) the mail-stack records so a fresh domain has
// MX/SPF/DMARC + mail.<domain> A before the operator has to do
// anything else. DKIM is the only record left out at this stage:
// the agent generates the key when the first email account lands
// for the domain, and the existing onEmailCreated hook re-runs
// EnsureForDomain (with DKIM-wait) to publish it then. The async
// dispatch is deliberate — fetching mail metadata from the agent
// blocks on a gRPC round-trip we don't want to inline into the
// domain-create HTTP response.
func (h *DNSHooks) onDomainCreated(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	h.seedDomain(ctx, e.AccountID, e.Domain, h.accountNodeID(ctx, e.AccountID))
}

// onAccountNodeChanged moves the account's DNS to its new node or to the
// dedicated addresses it now holds. In every zone the account owns, A
// records that pointed at the previous or current node's address or at a
// pool address of either node the account held are repointed to the
// account's IPv4 address, and AAAA records at such a pool address to its
// dedicated IPv6 address, or removed when it has none. Records the tenant
// aimed anywhere else are left alone. The default @ and www records are
// then filled in where the name has no address or CNAME record yet (the
// "account had no node" case), and the mail DNS pass reruns so the
// panel-managed mail records follow the node too. In a static account's zone
// only the site's own names are filled in, and there is no mail.
func (h *DNSHooks) onAccountNodeChanged(ctx context.Context, e Event) {
	if e.NodeID == nil {
		// Unassigned: there is no node to point anything at.
		return
	}
	nodeIDs := []uuid.UUID{*e.NodeID}
	if e.PreviousNodeID != nil && *e.PreviousNodeID != *e.NodeID {
		nodeIDs = append(nodeIDs, *e.PreviousNodeID)
	}
	old, err := h.formerAddresses(ctx, e.PreviousIPs, nodeIDs)
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: previous addresses lookup failed", "account_id", e.AccountID, "error", err)
		return
	}
	account, err := h.accounts.FindByID(ctx, e.AccountID)
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: account lookup failed", "account_id", e.AccountID, "error", err)
		return
	}
	static := account != nil && account.Kind == models.KindStatic
	domains, err := h.domains.ListByAccount(ctx, e.AccountID)
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: list account domains failed", "account_id", e.AccountID, "error", err)
		return
	}
	for i := range domains {
		d := &domains[i]
		zone := h.ensureZone(ctx, d)
		if zone == nil {
			recordPushError(ctx, fmt.Errorf("ensure DNS zone for %s failed", d.Name))
			continue
		}
		var touched bool
		var nodeID *uuid.UUID
		err := h.dnsRecords.WithZoneLock(ctx, zone.ID, func(records *repo.DnsRecordRepo) error {
			if _, err := records.LockDomain(ctx); err != nil {
				return fmt.Errorf("lock node DNS domain: %w", err)
			}
			var err error
			nodeID, err = records.LockAccountDNSNode(ctx, e.AccountID)
			if err != nil {
				return fmt.Errorf("lock node DNS placement: %w", err)
			}
			if nodeID == nil {
				return nil
			}
			// Events can arrive out of order after concurrent account edits.
			// Follow the committed placement, held stable through this pass.
			addrs, err := lookupAccountAddresses(ctx, records.Nodes(), e.AccountID, *nodeID)
			if err != nil {
				return fmt.Errorf("lookup DNS destination: %w", err)
			}
			if addrs.v4 == "" {
				return nil
			}
			touched, err = repointAddresses(ctx, records, zone.ID, d.Name, "A", old.v4, addrs.v4, addrs.node)
			if err != nil {
				return err
			}
			moved, err := repointAddresses(ctx, records, zone.ID, d.Name, "AAAA", old.v6, addrs.v6, "")
			if err != nil {
				return err
			}
			touched = touched || moved
			owners := []string{"@", "www"}
			if addrs.v6 != "" {
				subs, err := records.Subdomains().ListByDomain(ctx, d.ID)
				if err != nil {
					return fmt.Errorf("list DNS subdomains: %w", err)
				}
				for _, sub := range subs {
					owners = append(owners, sub.Prefix)
				}
			}
			if static {
				if owners, err = staticAddressOwners(ctx, records, zone.ID, d); err != nil {
					return err
				}
			}
			created, err := createDefaultAddresses(ctx, records, zone.ID, d.Name, owners, addrs)
			if err != nil {
				return err
			}
			touched = touched || created
			if touched {
				return records.IncrementZoneSerial(ctx)
			}
			return nil
		})
		if err != nil {
			recordPushError(ctx, err)
			slog.Warn("dns hooks: node change failed", "zone_id", zone.ID, "error", err)
			continue
		}
		if touched {
			h.emitDnsChanged(ctx, e.AccountID, d.ID)
		}
		if h.mailDNS != nil && nodeID != nil {
			h.dispatchMailDNSSeed(ctx, e.AccountID, d.ID, *nodeID)
		}
	}
}

// repointAddresses rewrites every record of type rtype (A or AAAA) in the
// zone whose address is in old to siteIP, or removes it when siteIP is
// empty. The mail and MTA-STS hosts answer on the node, never on a
// dedicated address: they go to mailIP instead, and are left alone when it
// is empty. A fleet nameserver's address belongs to its own node and is left
// alone too. When the same name already has a record for the target the old
// row is dropped instead, since the pair would otherwise collide on the
// record identity. Returns true if any row changed.
func repointAddresses(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, domain, rtype string, old map[string]bool, siteIP, mailIP string) (bool, error) {
	if len(old) == 0 {
		return false, nil
	}
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return false, fmt.Errorf("list node address records: %w", err)
	}
	mailHosts := map[string]bool{zoneOwner("mail", domain): true, zoneOwner(mtaSTSHostLabel, domain): true}
	target := func(rec *models.DnsRecord) (string, bool) {
		if mailHosts[zoneOwner(rec.Name, domain)] {
			return mailIP, mailIP != ""
		}
		return siteIP, true
	}
	nameservers, err := FleetNameserverOwners(ctx, records.Query(), domain)
	if err != nil {
		return false, err
	}
	hasNew := make(map[string]bool)
	for i := range current {
		rec := &current[i]
		if ip, _ := target(rec); dnsRecordType(rec.Type) == rtype && rec.Content == ip {
			hasNew[rec.Name+"\x00"+strconv.Itoa(rec.Priority)] = true
		}
	}
	changed := false
	for i := range current {
		rec := &current[i]
		newIP, move := target(rec)
		if !move || dnsRecordType(rec.Type) != rtype || rec.Content == newIP || !old[rec.Content] ||
			IsNameserverRecord(nameservers, rec.Name, domain) {
			continue
		}
		key := rec.Name + "\x00" + strconv.Itoa(rec.Priority)
		if newIP == "" || hasNew[key] {
			if err := records.Delete(ctx, rec.ID); err != nil {
				return false, fmt.Errorf("drop old %s %s: %w", rtype, rec.Name, err)
			}
		} else {
			rec.Content = newIP
			if err := records.Update(ctx, rec); err != nil {
				return false, fmt.Errorf("repoint %s %s: %w", rtype, rec.Name, err)
			}
			hasNew[key] = true
		}
		changed = true
	}
	return changed, nil
}

// onDomainDeleted removes the DNS zone (records cascade).
func (h *DNSHooks) onDomainDeleted(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	zone, err := h.dnsZones.FindByDomainID(ctx, e.Domain.ID)
	if err != nil || zone == nil {
		return
	}
	h.dnsZones.Delete(ctx, zone.ID) //nolint:errcheck
}

// onSubdomainCreated adds an A record for the subdomain prefix.
func (h *DNSHooks) onSubdomainCreated(ctx context.Context, e Event) {
	if h.seedSubdomain(ctx, e) {
		h.emitDnsChanged(ctx, e.AccountID, e.Subdomain.DomainID)
	}
}

// seedSubdomain shares address defaults with backfill, which publishes
// the complete parent zone once instead of pushing after every child.
func (h *DNSHooks) seedSubdomain(ctx context.Context, e Event) bool {
	if e.Subdomain == nil {
		return false
	}
	zone, err := h.dnsZones.FindByDomainID(ctx, e.Subdomain.DomainID)
	if err != nil || zone == nil {
		return false
	}
	addrs := h.accountAddresses(ctx, e.AccountID, h.accountNodeID(ctx, e.AccountID))
	if addrs.v4 == "" {
		return false
	}
	parent, err := h.domains.FindByID(ctx, e.Subdomain.DomainID)
	if err != nil || parent == nil {
		slog.Warn("dns hooks: parent domain lookup failed, skipping subdomain A",
			"domain_id", e.Subdomain.DomainID, "error", err)
		return false
	}
	if !h.ensureDefaultAddresses(ctx, zone.ID, parent.Name, e.Subdomain.Prefix, addrs) {
		return false
	}
	if err := h.dnsZones.IncrementSerial(ctx, zone.ID); err != nil {
		// Serial bump failure is recoverable (next full-state sync
		// re-derives the right serial), but the AgentPushHooks fires
		// right after this and would otherwise push records with a
		// stale serial silently. Log loudly so divergence is visible.
		slog.Warn("dns hooks: IncrementSerial failed; agent may receive records with stale serial",
			"zone_id", zone.ID, "error", err)
	}
	return true
}

// onSubdomainDeleted removes the default address records for the subdomain prefix. A
// subdomain removed with its domain is skipped: the domain's zone goes
// with it, and republishing it would push an update for a domain the
// node is about to drop.
func (h *DNSHooks) onSubdomainDeleted(ctx context.Context, e Event) {
	if e.Subdomain == nil {
		return
	}
	parent, err := h.domains.FindByID(ctx, e.Subdomain.DomainID)
	if err != nil {
		slog.Warn("dns hooks: parent domain lookup failed, skipping subdomain A removal",
			"domain_id", e.Subdomain.DomainID, "error", err)
		return
	}
	if parent == nil || parent.Status == models.DomainStatusDeleted {
		return
	}
	zone, err := h.dnsZones.FindByDomainID(ctx, e.Subdomain.DomainID)
	if err != nil || zone == nil {
		return
	}
	// Resource delivery already holds the account lock. Keep custom
	// addresses at the same owner intact, and those of a fleet nameserver.
	addrs, err := lookupAccountAddresses(ctx, h.nodes, e.AccountID, h.accountNodeID(ctx, e.AccountID))
	if err == nil {
		err = h.dnsRecords.WithZoneLock(ctx, zone.ID, func(records *repo.DnsRecordRepo) error {
			nameservers, err := FleetNameserverOwners(ctx, records.Query(), parent.Name)
			if err != nil {
				return err
			}
			current, err := records.ListByZone(ctx, zone.ID)
			if err != nil {
				return err
			}
			for _, rec := range current {
				if rec.Name != e.Subdomain.Prefix || IsNameserverRecord(nameservers, rec.Name, parent.Name) {
					continue
				}
				if (rec.Type == "A" && rec.Content == addrs.v4) || (rec.Type == "AAAA" && rec.Content == addrs.v6) {
					if err := records.Delete(ctx, rec.ID); err != nil {
						return err
					}
				}
			}
			return records.IncrementZoneSerial(ctx)
		})
	}
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: remove subdomain addresses", "zone_id", zone.ID, "error", err)
		return
	}
	h.emitDnsChanged(ctx, e.AccountID, e.Subdomain.DomainID)
}

// emitDnsChanged republishes the (subdomain-triggered) parent-zone
// mutation as an EventDomainDnsChanged so AgentPushHooks propagates
// the refreshed record set to the owning agent. Parent Domain is
// fetched so the subscriber gets a stable identifier; a missing
// parent is a panel-side consistency bug and is logged rather than
// silently propagating a nil Domain payload.
func (h *DNSHooks) emitDnsChanged(ctx context.Context, accountID uuid.UUID, domainID uuid.UUID) {
	if h.events == nil || h.domains == nil {
		return
	}
	domain, err := h.domains.FindByID(ctx, domainID)
	if err != nil || domain == nil {
		slog.Warn("dns hooks: parent domain lookup failed, skipping DnsChanged emit",
			"domain_id", domainID, "error", err)
		return
	}
	h.events.Emit(ctx, Event{
		Type: EventDomainDnsChanged, AccountID: accountID,
		Domain: domain,
	})
}

// --- helpers ---

func (h *DNSHooks) ensureZone(ctx context.Context, domain *models.Domain) *models.DnsZone {
	zone, err := h.zoneCreator.EnsureZone(ctx, domain)
	if errors.Is(err, ErrFleetNameserversUnset) {
		slog.Warn("dns hooks: DNS zone not created: fleet nameservers are not configured; set them in the admin DNS settings",
			"domain", domain.Name)
		return nil
	}
	if errors.Is(err, ErrDNSClusterCapacity) {
		slog.Error("dns hooks: DNS zone not created: the DNS cluster has no room for it",
			"domain", domain.Name, "error", err)
		return nil
	}
	if err != nil {
		slog.Warn("failed to create DNS zone", "domain", domain.Name, "error", err)
		return nil
	}
	return zone
}

// ensureDefaultAddresses publishes the account's default address records
// for owner (see createDefaultAddresses). Returns true when a row was added.
func (h *DNSHooks) ensureDefaultAddresses(ctx context.Context, zoneID uuid.UUID, domain, owner string, addrs siteAddresses) bool {
	created := false
	err := h.dnsRecords.WithZoneLock(ctx, zoneID, func(records *repo.DnsRecordRepo) error {
		var err error
		created, err = createDefaultAddresses(ctx, records, zoneID, domain, []string{owner}, addrs)
		return err
	})
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: default address failed", "zone_id", zoneID, "name", owner, "error", err)
		return false
	}
	return created
}

// createDefaultAddresses publishes "<owner> A <v4>" unless the name already
// has an A, AAAA or CNAME record, then "<owner> AAAA <v6>" for a dedicated
// IPv6 address unless the name has an AAAA or CNAME record or an A record
// for another address. A name the tenant pointed elsewhere (a CDN, another
// host) keeps its records, and no address is ever added next to a CNAME
// (RFC 1034 3.6.2). A fleet nameserver that has records gets none either.
// Returns true when a row was added.
func createDefaultAddresses(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, domain string, owners []string, addrs siteAddresses) (bool, error) {
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return false, fmt.Errorf("list default address records: %w", err)
	}
	nameservers, err := FleetNameserverOwners(ctx, records.Query(), domain)
	if err != nil {
		return false, err
	}
	byName := make(map[string][]models.DnsRecord)
	for _, rec := range current {
		key := zoneOwner(rec.Name, domain)
		byName[key] = append(byName[key], rec)
	}
	changed := false
	seen := map[string]bool{}
	for _, owner := range owners {
		key := zoneOwner(owner, domain)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(byName[key]) > 0 && IsNameserverRecord(nameservers, owner, domain) {
			continue
		}
		created, err := createOwnerAddresses(ctx, records, zoneID, owner, addrs, byName[key])
		if err != nil {
			return false, err
		}
		changed = changed || created
	}
	return changed, nil
}

// staticAddressOwners returns the names of a static site that follow the
// account's addresses: the domain itself, and the aliases in its zone that
// have an A record. An alias added after the zone gets its first by hand, and
// www is a name of the site only when the customer added it.
func staticAddressOwners(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, site *models.Domain) ([]string, error) {
	aliases, err := aliasesInZone(ctx, records.Query(), site)
	if err != nil {
		return nil, err
	}
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return nil, fmt.Errorf("list static site address records: %w", err)
	}
	owners := []string{"@"}
	for _, rec := range current {
		if dnsRecordType(rec.Type) == "A" && slices.Contains(aliases, domainname.RecordName(rec.Name, site.Name)) {
			owners = append(owners, rec.Name)
		}
	}
	return owners, nil
}

func createOwnerAddresses(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, owner string, addrs siteAddresses, current []models.DnsRecord) (bool, error) {
	var hasA, hasAAAA, foreign bool
	for _, rec := range current {
		switch dnsRecordType(rec.Type) {
		case "A":
			hasA = true
			foreign = foreign || rec.Content != addrs.v4
		case "AAAA":
			hasAAAA = true
		case "CNAME":
			return false, nil
		}
	}
	created := false
	if !hasA && !hasAAAA {
		if err := records.Create(ctx, &models.DnsRecord{ZoneID: zoneID, Type: "A", Name: owner, Content: addrs.v4, TTL: 3600}); err != nil {
			return false, fmt.Errorf("create default A %s: %w", owner, err)
		}
		hasA, created = true, true
	}
	if addrs.v6 != "" && hasA && !hasAAAA && !foreign {
		if err := records.Create(ctx, &models.DnsRecord{ZoneID: zoneID, Type: "AAAA", Name: owner, Content: addrs.v6, TTL: 3600}); err != nil {
			return false, fmt.Errorf("create default AAAA %s: %w", owner, err)
		}
		created = true
	}
	return created, nil
}

// siteAddresses are the addresses an account's sites answer on: its
// dedicated IPv4 address or else its node's, and its dedicated IPv6
// address if any. The node's own IPv6 address does not serve sites.
type siteAddresses struct{ v4, v6, node string }

// accountAddresses is lookupAccountAddresses for the seeding paths, which
// skip the records on a failed read.
func (h *DNSHooks) accountAddresses(ctx context.Context, accountID, nodeID uuid.UUID) siteAddresses {
	if nodeID == uuid.Nil {
		return siteAddresses{}
	}
	addrs, err := lookupAccountAddresses(ctx, h.nodes, accountID, nodeID)
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: account address lookup failed", "account_id", accountID, "error", err)
		return siteAddresses{}
	}
	return addrs
}

func lookupAccountAddresses(ctx context.Context, nodes *repo.NodeRepo, accountID, nodeID uuid.UUID) (siteAddresses, error) {
	node, err := nodes.FindByID(ctx, nodeID)
	if err != nil || node == nil {
		return siteAddresses{}, err
	}
	held, err := nodes.IPPool().ForAccount(ctx, accountID, false)
	if err != nil {
		return siteAddresses{}, err
	}
	addrs := siteAddresses{v4: node.IPAddress, node: node.IPAddress}
	for _, a := range held {
		if a.NodeID != nodeID {
			continue
		}
		if a.IsIPv6() {
			addrs.v6 = a.Address
		} else {
			addrs.v4 = a.Address
		}
	}
	return addrs, nil
}

// Use the committed transition. By the time DNS runs a released address
// may have left the pool or be serving a different account.
func (h *DNSHooks) formerAddresses(ctx context.Context, previous []string, nodeIDs []uuid.UUID) (struct{ v4, v6 map[string]bool }, error) {
	out := struct{ v4, v6 map[string]bool }{map[string]bool{}, map[string]bool{}}
	for _, addr := range previous {
		if strings.Contains(addr, ":") {
			out.v6[addr] = true
		} else {
			out.v4[addr] = true
		}
	}
	for _, id := range nodeIDs {
		node, err := h.nodes.FindByID(ctx, id)
		if err != nil {
			return out, err
		}
		if node != nil && node.IPAddress != "" {
			out.v4[node.IPAddress] = true
		}
	}
	return out, nil
}

// accountNodeID returns the agent node UUID an account is placed
// on, or uuid.Nil if the account is unplaced.
func (h *DNSHooks) accountNodeID(ctx context.Context, accountID uuid.UUID) uuid.UUID {
	acct, err := h.accounts.FindByID(ctx, accountID)
	if err != nil || acct == nil || acct.NodeID == nil {
		return uuid.Nil
	}
	return *acct.NodeID
}
