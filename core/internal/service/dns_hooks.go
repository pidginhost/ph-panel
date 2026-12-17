package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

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
// assigned. It reports whether the zone exists.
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
	ip := h.nodeIP(ctx, &nodeID)
	if ip == "" {
		return true
	}
	h.ensureDefaultA(ctx, zone.ID, domain.Name, "@", ip)
	h.ensureDefaultA(ctx, zone.ID, domain.Name, "www", ip)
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

// onAccountNodeChanged moves the account's DNS to its new node. In every
// zone the account owns, A records that pointed at the previous node's
// address are repointed to the new node's; records the tenant aimed
// anywhere else are left alone. The default @ and www A records are then
// filled in where the name has no address or CNAME record yet (the
// "account had no node" case), and the mail DNS pass reruns so the
// panel-managed mail records follow the node too.
func (h *DNSHooks) onAccountNodeChanged(ctx context.Context, e Event) {
	if e.NodeID == nil {
		// Unassigned: there is no node to point anything at.
		return
	}
	oldIP := ""
	if e.PreviousNodeID != nil {
		node, err := h.nodes.FindByID(ctx, *e.PreviousNodeID)
		if err != nil {
			recordPushError(ctx, err)
			slog.Warn("dns hooks: previous node lookup failed", "node_id", e.PreviousNodeID, "error", err)
			return
		}
		if node != nil {
			oldIP = node.IPAddress
		}
	}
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
			node, err := h.nodes.FindByID(ctx, *nodeID)
			if err != nil {
				return fmt.Errorf("lookup DNS destination: %w", err)
			}
			if node == nil || node.IPAddress == "" {
				return nil
			}
			touched, err = repointNodeAddress(ctx, records, zone.ID, oldIP, node.IPAddress)
			if err != nil {
				return err
			}
			for _, owner := range []string{"@", "www"} {
				created, err := createDefaultA(ctx, records, zone.ID, d.Name, owner, node.IPAddress)
				if err != nil {
					return err
				}
				touched = touched || created
			}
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

// repointNodeAddress rewrites every A record in the zone whose address is
// oldIP to newIP. When the same name already has an A record for newIP
// the old row is dropped instead, since the pair would otherwise collide
// on the record identity. Returns true if any row changed.
func repointNodeAddress(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, oldIP, newIP string) (bool, error) {
	if oldIP == "" || oldIP == newIP {
		return false, nil
	}
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return false, fmt.Errorf("list node address records: %w", err)
	}
	hasNew := make(map[string]bool)
	for _, rec := range current {
		if dnsRecordType(rec.Type) == "A" && rec.Content == newIP {
			hasNew[rec.Name+"\x00"+strconv.Itoa(rec.Priority)] = true
		}
	}
	changed := false
	for i := range current {
		rec := &current[i]
		if dnsRecordType(rec.Type) != "A" || rec.Content != oldIP {
			continue
		}
		key := rec.Name + "\x00" + strconv.Itoa(rec.Priority)
		if hasNew[key] {
			if err := records.Delete(ctx, rec.ID); err != nil {
				return false, fmt.Errorf("drop old node A %s: %w", rec.Name, err)
			}
		} else {
			rec.Content = newIP
			if err := records.Update(ctx, rec); err != nil {
				return false, fmt.Errorf("repoint A %s: %w", rec.Name, err)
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
	ip := h.accountNodeIP(ctx, e.AccountID)
	if ip == "" {
		return false
	}
	parent, err := h.domains.FindByID(ctx, e.Subdomain.DomainID)
	if err != nil || parent == nil {
		slog.Warn("dns hooks: parent domain lookup failed, skipping subdomain A",
			"domain_id", e.Subdomain.DomainID, "error", err)
		return false
	}
	if !h.ensureDefaultA(ctx, zone.ID, parent.Name, e.Subdomain.Prefix, ip) {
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

// onSubdomainDeleted removes the A record for the subdomain prefix. A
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
	records, err := h.dnsRecords.ListByZone(ctx, zone.ID)
	if err != nil {
		return
	}
	for _, rec := range records {
		if rec.Type == "A" && rec.Name == e.Subdomain.Prefix {
			h.dnsRecords.Delete(ctx, rec.ID) //nolint:errcheck
		}
	}
	if err := h.dnsZones.IncrementSerial(ctx, zone.ID); err != nil {
		// Serial bump failure is recoverable (next full-state sync
		// re-derives the right serial), but the AgentPushHooks fires
		// right after this and would otherwise push records with a
		// stale serial silently. Log loudly so divergence is visible.
		slog.Warn("dns hooks: IncrementSerial failed; agent may receive records with stale serial",
			"zone_id", zone.ID, "error", err)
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

// ensureDefaultA publishes "<owner> A <ip>" unless the name already has
// an A, AAAA or CNAME record. A name the tenant pointed elsewhere (a CDN,
// another host) keeps its records, and no A is ever added next to a
// CNAME (RFC 1034 3.6.2). Returns true when a row was added.
func (h *DNSHooks) ensureDefaultA(ctx context.Context, zoneID uuid.UUID, domain, owner, ip string) bool {
	created := false
	err := h.dnsRecords.WithZoneLock(ctx, zoneID, func(records *repo.DnsRecordRepo) error {
		var err error
		created, err = createDefaultA(ctx, records, zoneID, domain, owner, ip)
		return err
	})
	if err != nil {
		recordPushError(ctx, err)
		slog.Warn("dns hooks: default address failed", "zone_id", zoneID, "name", owner, "error", err)
		return false
	}
	return created
}

func createDefaultA(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, domain, owner, ip string) (bool, error) {
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return false, fmt.Errorf("list default address records: %w", err)
	}
	want := zoneOwner(owner, domain)
	for _, rec := range current {
		if zoneOwner(rec.Name, domain) != want {
			continue
		}
		switch dnsRecordType(rec.Type) {
		case "A", "AAAA", "CNAME":
			return false, nil
		}
	}
	if err := records.Create(ctx, &models.DnsRecord{ZoneID: zoneID, Type: "A", Name: owner, Content: ip, TTL: 3600}); err != nil {
		return false, fmt.Errorf("create default A %s: %w", owner, err)
	}
	return true, nil
}

func (h *DNSHooks) accountNodeIP(ctx context.Context, accountID uuid.UUID) string {
	acct, err := h.accounts.FindByID(ctx, accountID)
	if err != nil || acct == nil || acct.NodeID == nil {
		return ""
	}
	return h.nodeIP(ctx, acct.NodeID)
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

func (h *DNSHooks) nodeIP(ctx context.Context, nodeID *uuid.UUID) string {
	if nodeID == nil {
		return ""
	}
	node, err := h.nodes.FindByID(ctx, *nodeID)
	if err != nil || node == nil {
		return ""
	}
	return node.IPAddress
}
