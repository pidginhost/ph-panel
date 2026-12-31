package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// MailDNSAutoConfig owns the "first email account on a domain"
// flow: it asks the agent for the DKIM record (the agent generates
// the keypair when the mail provisioner creates the first mailbox
// for that domain), then writes MX/SPF/DKIM/DMARC rows into the
// panel's dns_records table. The existing onDomainDnsChanged hook
// fires automatically when records change so the agent gets a
// fresh zone push without an explicit dispatch here.
//
// Ownership: rows this type creates are marked managed and are the
// only rows it ever updates or removes. A record the tenant published
// (or edited, which clears the flag) keeps its slot: the panel does
// not rewrite it and does not publish a competing record next to it.
//
// Idempotent: each call diffs against the live record set and
// only writes records that don't already match. Re-running on a
// fully-provisioned domain is a no-op.
type MailDNSAutoConfig struct {
	pusher     *ApplyChangePusher
	domains    *repo.DomainRepo
	accounts   *repo.AccountRepo
	dnsZones   *repo.DnsZoneRepo
	dnsRecords *repo.DnsRecordRepo
	nodes      *repo.NodeRepo
	events     *EventDispatcher
	logger     *slog.Logger
	panelHost  string

	// pollInterval / pollDeadline cap how long we wait for the
	// agent to generate DKIM. The mail provisioner generates the
	// key during the EmailAccount push, so a small interval and a
	// short deadline are sufficient.
	pollInterval time.Duration
	pollDeadline time.Duration
}

func NewMailDNSAutoConfig(
	pusher *ApplyChangePusher,
	domains *repo.DomainRepo,
	accounts *repo.AccountRepo,
	dnsZones *repo.DnsZoneRepo,
	dnsRecords *repo.DnsRecordRepo,
	nodes *repo.NodeRepo,
	events *EventDispatcher,
	logger *slog.Logger,
	panelPublicURL string,
) *MailDNSAutoConfig {
	if logger == nil {
		logger = slog.Default()
	}
	return &MailDNSAutoConfig{
		pusher:       pusher,
		domains:      domains,
		accounts:     accounts,
		dnsZones:     dnsZones,
		dnsRecords:   dnsRecords,
		nodes:        nodes,
		events:       events,
		logger:       logger,
		panelHost:    panelDiscoveryHost(panelPublicURL),
		pollInterval: 1 * time.Second,
		pollDeadline: 10 * time.Second,
	}
}

// EnsureForDomain populates a domain's zone with MX/SPF/DKIM/DMARC.
// nodeID is the agent that owns the tenant; the DKIM record is
// fetched over its MailService client. accountID is needed so the
// emitted EventDomainDnsChanged carries enough context for the
// existing push hook to find the owning agent.
//
// Defaults to waiting for the agent's DKIM key to land before
// publishing. Use EnsureForDomainNoDKIMWait when called from a
// flow where DKIM isn't expected yet (e.g. on domain create with
// no email accounts) — that path skips the 10-second poll and
// emits the MX/SPF/DMARC + mail.<domain> A records immediately;
// DKIM is filled in later when the first email account is added
// and EnsureForDomain re-runs idempotently.
func (a *MailDNSAutoConfig) EnsureForDomain(ctx context.Context, accountID, domainID, nodeID uuid.UUID) error {
	return a.ensure(ctx, accountID, domainID, nodeID, true)
}

// EnsureForDomainNoDKIMWait is the no-poll variant — see
// EnsureForDomain.
func (a *MailDNSAutoConfig) EnsureForDomainNoDKIMWait(ctx context.Context, accountID, domainID, nodeID uuid.UUID) error {
	return a.ensure(ctx, accountID, domainID, nodeID, false)
}

// disableMTASTSForDomain retracts panel-owned MTA-STS DNS records when
// a domain's policy is off or mail is remote-routed. It deliberately
// avoids the agent: turning a policy off must not depend on the mail
// node being reachable.
func (a *MailDNSAutoConfig) disableMTASTSForDomain(ctx context.Context, accountID, domainID uuid.UUID) error {
	domain, err := a.domains.FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("domain lookup: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain lookup: not found")
	}
	if models.NormalizeMTASTSMode(domain.MTASTSMode) != models.MTASTSModeNone &&
		!strings.EqualFold(strings.TrimSpace(domain.MailRouting), models.DomainMailRoutingRemote) {
		return nil
	}

	zone, err := a.dnsZones.FindByDomainID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("zone lookup: %w", err)
	}
	if zone == nil {
		a.logger.Warn("mail dns: no zone for domain; skipping mta-sts disable",
			"domain_id", domainID, "domain", domain.Name)
		return nil
	}

	var changed bool
	err = a.dnsRecords.WithZoneLock(ctx, zone.ID, func(records *repo.DnsRecordRepo) error {
		var err error
		domain, err = records.LockDomain(ctx)
		if err != nil {
			return fmt.Errorf("reload domain policy: %w", err)
		}
		if models.NormalizeMTASTSMode(domain.MTASTSMode) != models.MTASTSModeNone &&
			!strings.EqualFold(strings.TrimSpace(domain.MailRouting), models.DomainMailRoutingRemote) {
			return nil
		}
		current, err := records.ListByZone(ctx, zone.ID)
		if err != nil {
			return fmt.Errorf("list records: %w", err)
		}
		_, changed, err = pruneObsoleteMTASTSRecords(ctx, records, current, nil)
		return err
	})
	if err != nil {
		return fmt.Errorf("disable mail DNS policy: %w", err)
	}
	if changed && a.events != nil {
		a.events.Emit(ctx, Event{
			Type:      EventDomainDnsChanged,
			AccountID: accountID,
			Domain:    domain,
		})
	}
	return nil
}

func (a *MailDNSAutoConfig) ensure(ctx context.Context, accountID, domainID, nodeID uuid.UUID, waitForDKIM bool) error {
	domain, err := a.domains.FindByID(ctx, domainID)
	if err != nil || domain == nil {
		return fmt.Errorf("domain lookup: %w", err)
	}
	if domain.OwnershipVerifiedAt == nil {
		// The node takes no mail for the domain and holds no DKIM key for
		// it yet; the verification publishes its mail DNS.
		return nil
	}
	account, err := a.accounts.FindByID(ctx, domain.AccountID)
	if err != nil {
		return fmt.Errorf("account lookup: %w", err)
	}
	if account != nil && account.Kind == models.KindStatic {
		// Static accounts have no mail, also when one site has a zone.
		return nil
	}
	zone, err := a.dnsZones.FindByDomainID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("zone lookup: %w", err)
	}
	if zone == nil {
		// No zone — the panel can't write records. The DNS provisioner
		// hasn't been wired for this domain; surface as a warn so an
		// operator who skipped the DNS path knows email DNS will need
		// to be set manually.
		a.logger.Warn("mail dns: no zone for domain; skipping auto-config",
			"domain_id", domainID, "domain", domain.Name)
		return nil
	}

	nodeAgentURL := ""
	if a.nodes != nil {
		if node, _ := a.nodes.FindByID(ctx, nodeID); node != nil {
			nodeAgentURL = node.AgentURL
		}
	}
	mailDNS, err := a.fetchMailDNS(ctx, nodeID, domain.Name, nodeAgentURL, waitForDKIM)
	if err != nil {
		return fmt.Errorf("agent mail dns: %w", err)
	}
	var changed bool
	err = a.dnsRecords.WithZoneLock(ctx, zone.ID, func(records *repo.DnsRecordRepo) error {
		var err error
		domain, err = records.LockDomain(ctx)
		if err != nil {
			return fmt.Errorf("reload domain policy: %w", err)
		}
		currentNodeID, err := records.LockAccountDNSNode(ctx, domain.AccountID)
		if err != nil {
			return fmt.Errorf("reload account placement: %w", err)
		}
		// Agent RPCs run outside the transaction. A move or rollback may
		// have completed while this result was in flight or waiting to write.
		if currentNodeID == nil || *currentNodeID != nodeID {
			return nil
		}
		if mailDNS.senders, err = dedicatedSenders(ctx, records.Nodes().IPPool(), domain.AccountID, nodeID); err != nil {
			return fmt.Errorf("dedicated addresses: %w", err)
		}
		current, err := records.ListByZone(ctx, zone.ID)
		if err != nil {
			return fmt.Errorf("list records: %w", err)
		}
		desired := buildDomainMailDNS(domain.Name, a.panelHost, mailDNS, current, domain.MailRouting, domain.MTASTSMode)
		current, changed, err = pruneObsoleteMTASTSRecords(ctx, records, current, desired)
		if err != nil {
			return err
		}
		for _, want := range desired {
			wrote, err := upsertRecord(ctx, records, zone.ID, domain.Name, current, want)
			if err != nil {
				return err
			}
			changed = changed || wrote
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile mail DNS: %w", err)
	}

	if changed && a.events != nil {
		a.events.Emit(ctx, Event{
			Type:      EventDomainDnsChanged,
			AccountID: accountID,
			Domain:    domain,
		})
	}
	return nil
}

// mailDNSResult captures everything the agent + node tell us about
// where mail for a domain lands. The panel uses this to write the
// matching A/MX/TXT records into the domain's zone. The MX target
// hostname isn't carried — buildMailRecords always uses
// mail.<domain>, an A record we publish ourselves under the
// tenant's zone, so any agent-reported hostname would be ignored.
type mailDNSResult struct {
	mailIPv4 string
	mailIPv6 string
	dkim     *agentv1.DKIMRecord
	// senders are the account's dedicated addresses its mail leaves from.
	senders []string
}

// fetchMailDNS dials the agent and asks for the DKIM record + the
// agent's public IP. When waitForDKIM is true it polls until the
// agent reports a key (the mail provisioner generates DKIM during
// the concurrent EmailAccount push, so we need to wait it out);
// when false it returns immediately with whatever the agent has —
// used by the domain-create path where no email account exists
// yet and DKIM will be filled in later when the first account
// triggers EnsureForDomain again.
//
// nodeAgentURL is the panel's stored agent_url for the node. We
// fall back to its host portion when the agent itself can't
// determine a global IP (NAT'd dev boxes mostly).
func (a *MailDNSAutoConfig) fetchMailDNS(ctx context.Context, nodeID uuid.UUID, domain, nodeAgentURL string, waitForDKIM bool) (*mailDNSResult, error) {
	if a.pusher == nil {
		return nil, errors.New("nil pusher")
	}

	deadline := time.Now().Add(a.pollDeadline)
	for {
		filesC, derr := a.pusher.FilesClient(ctx, nodeID)
		if derr != nil {
			return nil, derr
		}
		mailC := agentv1.NewMailServiceClient(filesC.Conn())
		resp, rerr := mailC.GetMailDNS(ctx, &agentv1.GetMailDNSRequest{Domain: domain})
		_ = filesC.Close()
		if rerr != nil {
			return nil, rerr
		}
		ready := !waitForDKIM || resp.GetDkimRecord().GetPresent() || time.Now().After(deadline)
		if ready {
			out := &mailDNSResult{
				mailIPv4: resp.GetMailIpv4(),
				mailIPv6: resp.GetMailIpv6(),
				dkim:     resp.GetDkimRecord(),
			}
			if out.mailIPv4 == "" {
				out.mailIPv4 = hostFromAgentURL(nodeAgentURL)
			}
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(a.pollInterval):
		}
	}
}

// dedicatedSenders lists the account's dedicated addresses on nodeID that
// its mail leaves from, using the same HELO decision as the agent payload.
func dedicatedSenders(ctx context.Context, ips *repo.NodeIPRepo, accountID, nodeID uuid.UUID) ([]string, error) {
	held, err := ips.ForAccount(ctx, accountID, false)
	if err != nil {
		return nil, err
	}
	if dedicatedHELO(held) == "" {
		return nil, nil
	}
	var out []string
	for _, a := range held {
		if a.NodeID == nodeID {
			out = append(out, a.Address)
		}
	}
	return out, nil
}

// hostFromAgentURL strips scheme + port from a panel-stored agent
// URL. "https://1.2.3.4:9090" → "1.2.3.4"; an empty or malformed
// input returns "" so the caller can decide whether to fall back
// to "mail.<domain>" or fail.
func hostFromAgentURL(u string) string {
	for _, scheme := range []string{"https://", "http://", "grpc://", "grpcs://"} {
		if strings.HasPrefix(u, scheme) {
			u = strings.TrimPrefix(u, scheme)
			break
		}
	}
	if i := strings.IndexByte(u, '/'); i >= 0 {
		u = u[:i]
	}
	if i := strings.LastIndexByte(u, ':'); i >= 0 {
		u = u[:i]
	}
	if ip := net.ParseIP(u); ip != nil && ip.To4() != nil {
		return ip.String()
	}
	return ""
}

func panelDiscoveryHost(publicURL string) string {
	raw := strings.TrimSpace(publicURL)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(parsed.Hostname())), ".")
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ""
	}
	return host
}

const autodiscoverSRVOwner = "_autodiscover._tcp"

func buildMailDiscoveryRecords(domain, panelHost string, current []models.DnsRecord) []models.DnsRecord {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	panelHost = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(panelHost)), ".")
	if domain == "" || panelHost == "" {
		return nil
	}

	out := make([]models.DnsRecord, 0, 3)
	for _, owner := range []string{"autoconfig", "autodiscover"} {
		if panelHost == owner+"."+domain || hasDNSOwner(current, domain, owner, "CNAME") {
			continue
		}
		out = append(out, models.DnsRecord{
			Type:    "CNAME",
			Name:    owner,
			TTL:     3600,
			Content: panelHost + ".",
		})
	}
	// Outlook can use the panel host's certificate when it follows the SRV target.
	if !hasDNSOwner(current, domain, autodiscoverSRVOwner, "SRV") {
		out = append(out, models.DnsRecord{
			Type:    "SRV",
			Name:    autodiscoverSRVOwner,
			TTL:     3600,
			Content: "0 443 " + panelHost + ".",
		})
	}
	return out
}

// Only the matching managed row can follow a panel hostname change.
// Any other record at the owner reserves the name, regardless of type.
func hasDNSOwner(records []models.DnsRecord, domain, owner, typ string) bool {
	for _, record := range records {
		if zoneOwner(record.Name, domain) == owner && (!record.Managed || dnsRecordType(record.Type) != typ) {
			return true
		}
	}
	return false
}

// buildMailRecords returns the canonical mail-stack record set for
// a domain. Layout:
//
//   - mail.<domain> A   — points at the agent IP so the MX target
//     actually resolves. Skipped when we can't determine an IP.
//   - @ MX 10 mail.<domain>. — Content holds the bare target. The
//     panel→agent converter (DnsRecordsToProto) prepends the
//     priority from r.Priority, so we MUST NOT include "10 " here
//     or the agent receives "10 10 mail.example.com." and Knot
//     refuses the rdata.
//   - @ TXT "v=spf1 ..." — authorizes the agent's IP via ip4:.
//     ~all (soft-fail) gives operators time to find SPF mistakes
//     before mail starts bouncing; tightening to -all is a
//     deliberate later step in the DNS UI.
//   - _dmarc TXT "v=DMARC1; p=none; ..." — passive observation by
//     default. rua reports go to dmarc-reports@<domain>: a
//     descriptive name we expect operators to set up as a
//     forwarder when they want the reports.
//   - <selector>._domainkey TXT "v=DKIM1; k=rsa; p=…" — value is
//     RFC 6376 § 3.6.2.2 chunked into 255-byte segments because
//     RSA-2048 public keys exceed the single-string TXT limit.
//
// buildDomainMailDNS assembles the full desired DNS record set for a
// mail domain: the canonical mail stack (A/MX/SPF/DMARC/DKIM), client
// autoconfig discovery, RFC 6186/6764 service SRV/TXT, and — when
// mtaSTSMode is "testing"/"enforce" — the MTA-STS host + _mta-sts TXT.
// Pure: callers diff the result against the live zone.
//
// Remote-routed mail is received, stored and served by another
// provider, so the MX, SPF, DMARC, mail host, client discovery and
// MTA-STS records are the tenant's to publish. Only the panel's own DKIM
// key (selector "phpanel") is published there, for mail the node itself
// sends for the domain.
func buildDomainMailDNS(domain, panelHost string, m *mailDNSResult, current []models.DnsRecord, mailRouting, mtaSTSMode string) []models.DnsRecord {
	if strings.EqualFold(strings.TrimSpace(mailRouting), models.DomainMailRoutingRemote) {
		if rec, ok := buildDKIMRecord(m); ok {
			return []models.DnsRecord{rec}
		}
		return nil
	}
	desired := buildMailRecords(domain, m)
	desired = append(desired, buildMailDiscoveryRecords(domain, panelHost, current)...)
	desired = append(desired, buildMailServiceDiscoveryRecords(domain)...)
	var v4, v6 string
	if m != nil {
		v4, v6 = m.mailIPv4, m.mailIPv6
	}
	desired = append(desired, buildMTASTSRecords(domain, v4, v6, mtaSTSMode)...)
	return desired
}

func buildMailRecords(domain string, m *mailDNSResult) []models.DnsRecord {
	if m == nil {
		m = &mailDNSResult{}
	}

	// MX target is always mail.<domain> regardless of what the
	// agent reports as its own hostname. The agent's hostname can
	// resolve to a cluster-internal RFC1918 IP (we observed a
	// provider's internal naming returning 10.x.x.x in public
	// DNS), which would silently break external mail delivery
	// because resolvers can't reach a private IP. The per-domain
	// "mail" subdomain is in DNS we control here on the panel and
	// the A record we publish below points at the agent's *public*
	// IP — guaranteeing the MX target resolves correctly for any
	// external sender.
	mailHost := "mail." + domain

	out := make([]models.DnsRecord, 0, 5)

	// mail.<domain> A → agent IP. Only emitted when we know the
	// IP; otherwise the operator points the MX elsewhere and our
	// presence here would just collide. Subdomain form so the A
	// is independent of the apex domain's webserver IP.
	if m.mailIPv4 != "" {
		out = append(out, models.DnsRecord{
			Type: "A", Name: "mail", TTL: 3600,
			Content: m.mailIPv4,
		})
	}
	if m.mailIPv6 != "" {
		out = append(out, models.DnsRecord{
			Type: "AAAA", Name: "mail", TTL: 3600,
			Content: m.mailIPv6,
		})
	}

	// MX → mail.<domain>. — content is JUST the target. The proto
	// converter prepends Priority on the way to the agent.
	out = append(out, models.DnsRecord{
		Type: "MX", Name: "@", TTL: 3600, Priority: 10,
		Content: mailHost + ".",
	})

	// SPF: authorise the MX, the apex A, and the agent IP. The
	// `mx` mechanism is redundant when the MX target is on the
	// same IP, but defensive — it covers the case where an
	// operator points MX elsewhere later. ip4: / ip6: cover the
	// node's shared sending addresses and the account's dedicated
	// addresses its mail leaves from.
	spf := buildSPF(m.mailIPv4, m.mailIPv6, m.senders...)
	out = append(out, models.DnsRecord{
		Type: "TXT", Name: "@", TTL: 3600,
		Content: quoteTXT(spf),
	})

	// DMARC: passive default with reporting addressed to a
	// well-known mailbox the tenant has to set up. p=none is the
	// only value safe to publish without operator review — anything
	// stricter risks dropping legitimate mail before the tenant has
	// vetted their DKIM/SPF posture in the wild.
	dmarc := fmt.Sprintf(
		"v=DMARC1; p=none; rua=mailto:dmarc-reports@%s; aspf=r; adkim=r; fo=1",
		domain,
	)
	out = append(out, models.DnsRecord{
		Type: "TXT", Name: "_dmarc", TTL: 3600,
		Content: quoteTXT(dmarc),
	})

	if rec, ok := buildDKIMRecord(m); ok {
		out = append(out, rec)
	}
	return out
}

// buildDKIMRecord returns the <selector>._domainkey TXT for the agent's
// DKIM key, or false when the agent has not generated one yet.
func buildDKIMRecord(m *mailDNSResult) (models.DnsRecord, bool) {
	if m == nil || m.dkim == nil || !m.dkim.GetPresent() || m.dkim.GetSelector() == "" {
		return models.DnsRecord{}, false
	}
	return models.DnsRecord{
		Type: "TXT", Name: m.dkim.GetSelector() + "._domainkey", TTL: 3600,
		Content: chunkTXT(m.dkim.GetValue()),
	}, true
}

// davDiscoveryPort is the port the agent's tenant-facing CalDAV/CardDAV
// HTTPS listener binds (internal/dav/listener default ":8843"). Clients
// honour the SRV port, so autodiscovery works without a 443 front.
const davDiscoveryPort = 8843

// mailDiscoverySRVOwners fixes the emit order so output is stable for
// tests and zone diffs.
var mailDiscoverySRVOwners = []string{
	"_imaps._tcp", "_submission._tcp",
	"_imap._tcp", "_submissions._tcp", "_pop3s._tcp", "_pop3._tcp",
	"_caldavs._tcp", "_carddavs._tcp",
}

// mailDiscoverySRVOwnerSet identifies the protocol slots shared by panel
// defaults and tenant service-discovery records.
var mailDiscoverySRVOwnerSet = func() map[string]struct{} {
	m := map[string]struct{}{autodiscoverSRVOwner: {}}
	for _, o := range mailDiscoverySRVOwners {
		m[o] = struct{}{}
	}
	return m
}()

// mailDiscoverySRVContent maps each owned autodiscovery SRV owner name
// to its "weight port target"-or-disable content. Priority is always 0;
// targets reference mail.<domain>, the A record buildMailRecords
// already publishes.
func mailDiscoverySRVContent(domain string) map[string]string {
	mailHost := "mail." + domain + "."
	return map[string]string{
		// RFC 6186 secure client autodiscovery for the services the
		// stack actually exposes: IMAPS on 993 and message submission
		// on 587 (STARTTLS) — the same endpoints the panel's
		// /mail/config-v1.1.xml autoconfig advertises.
		"_imaps._tcp":      fmt.Sprintf("1 993 %s", mailHost),
		"_submission._tcp": fmt.Sprintf("1 587 %s", mailHost),
		// RFC 6186 "do-not-use" markers (target "."): tell clients these
		// variants are intentionally unavailable so they never probe
		// them. Plaintext IMAP (143) and POP3 (110) are never offered;
		// implicit-TLS submission (465) and POP3S (995) are not served
		// by this stack, so steer clients to IMAPS + 587 submission.
		"_imap._tcp":        "0 0 .",
		"_submissions._tcp": "0 0 .",
		"_pop3s._tcp":       "0 0 .",
		"_pop3._tcp":        "0 0 .",
		// RFC 6764 CalDAV/CardDAV autodiscovery on the DAV listener port.
		"_caldavs._tcp":  fmt.Sprintf("1 %d %s", davDiscoveryPort, mailHost),
		"_carddavs._tcp": fmt.Sprintf("1 %d %s", davDiscoveryPort, mailHost),
	}
}

// mailDiscoveryDavTXT maps the CalDAV/CardDAV SRV owners to the RFC 6764
// "path" TXT pointing clients at the well-known context path the agent's
// DAV listener serves.
var mailDiscoveryDavTXT = map[string]string{
	"_caldavs._tcp":  "path=/.well-known/caldav",
	"_carddavs._tcp": "path=/.well-known/carddav",
}

// buildMailServiceDiscoveryRecords returns the RFC 6186/6764 client
// autodiscovery record set for a mail domain: TLS-RPT, secure-protocol
// SRV (IMAPS/Submission/POP3S), the plaintext "do-not-use" SRV markers,
// and CalDAV/CardDAV SRV + path TXT. JMAP is intentionally omitted — the
// stack exposes no JMAP endpoint. MTA-STS is assembled separately because
// it is gated by the per-domain policy mode.
//
// Every target references mail.<domain> (published by buildMailRecords)
// and uses priority 0 so DnsRecordsToProto folds it into well-formed SRV
// rdata.
func buildMailServiceDiscoveryRecords(domain string) []models.DnsRecord {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" {
		return nil
	}

	srv := mailDiscoverySRVContent(domain)
	out := make([]models.DnsRecord, 0, 1+len(mailDiscoverySRVOwners)+len(mailDiscoveryDavTXT))

	// TLS-RPT: let remote senders report TLS failures. Harmless when
	// unread; rua is the conventional postmaster mailbox.
	out = append(out, models.DnsRecord{
		Type: "TXT", Name: "_smtp._tls", TTL: 3600,
		Content: quoteTXT(fmt.Sprintf("v=TLSRPTv1; rua=mailto:postmaster@%s", domain)),
	})

	for _, owner := range mailDiscoverySRVOwners {
		out = append(out, models.DnsRecord{
			Type: "SRV", Name: owner, TTL: 3600, Priority: 0,
			Content: srv[owner],
		})
	}

	for _, owner := range []string{"_caldavs._tcp", "_carddavs._tcp"} {
		out = append(out, models.DnsRecord{
			Type: "TXT", Name: owner, TTL: 3600,
			Content: quoteTXT(mailDiscoveryDavTXT[owner]),
		})
	}

	return out
}

// buildSPF assembles the SPF record content. We always include
// `a mx` so the apex web IP and any future MX target are
// authorised, then ip4:/ip6: for the agent's sending IPs. ~all
// (soft-fail) gives a graceful failure mode for the inevitable
// SPF surprises on first deployment.
func buildSPF(ipv4, ipv6 string, senders ...string) string {
	parts := []string{"v=spf1", "a", "mx"}
	if ipv4 != "" {
		parts = append(parts, "ip4:"+ipv4)
	}
	if ipv6 != "" {
		parts = append(parts, "ip6:"+ipv6)
	}
	for _, ip := range senders {
		if strings.Contains(ip, ":") {
			parts = append(parts, "ip6:"+ip)
		} else {
			parts = append(parts, "ip4:"+ip)
		}
	}
	parts = append(parts, "~all")
	return strings.Join(parts, " ")
}

// quoteTXT wraps a single short TXT value in the quoted form Knot
// expects ("…"). Use this for values that fit in a single 255-byte
// segment — SPF/DMARC. DKIM keys go through chunkTXT instead.
func quoteTXT(s string) string {
	return `"` + escapeTXT(s) + `"`
}

// chunkTXT breaks a TXT value longer than 255 bytes into multiple
// 255-byte quoted segments separated by spaces — RFC 1035 §3.3.14
// requires each character-string in a TXT to be ≤255 octets, and
// receivers reassemble adjacent segments. Knot's CLI accepts the
// same syntax (`"a" "b"`).
func chunkTXT(s string) string {
	const max = 255
	s = escapeTXT(s)
	if len(s) <= max {
		return `"` + s + `"`
	}
	var b strings.Builder
	b.Grow(len(s) + len(s)/max*3)
	for i := 0; i < len(s); i += max {
		end := i + max
		if end > len(s) {
			end = len(s)
		}
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteByte('"')
		b.WriteString(s[i:end])
		b.WriteByte('"')
	}
	return b.String()
}

// escapeTXT escapes the two characters that have to survive the
// shell + zone-file round-trip: backslash and double-quote. Other
// characters Knot accepts as-is.
func escapeTXT(s string) string {
	if !strings.ContainsAny(s, `\"`) {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return r.Replace(s)
}

// upsertRecord applies planMailRecord's decision for one desired record.
// Returns true if a row was inserted or updated.
func upsertRecord(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, domain string, current []models.DnsRecord, want models.DnsRecord) (bool, error) {
	want.ZoneID = zoneID
	action, rec := planMailRecord(domain, current, want)
	switch action {
	case mailRecordCreate:
		if err := records.Create(ctx, &rec); err != nil {
			return false, fmt.Errorf("insert mail DNS %s %s: %w", rec.Type, rec.Name, err)
		}
		return true, nil
	case mailRecordUpdate:
		if err := records.Update(ctx, &rec); err != nil {
			return false, fmt.Errorf("update mail DNS %s %s: %w", rec.Type, rec.Name, err)
		}
		return true, nil
	default:
		return false, nil
	}
}

// mailRecordAction is what the mail DNS pass does with one desired record.
type mailRecordAction int

const (
	mailRecordKeep mailRecordAction = iota
	mailRecordCreate
	mailRecordUpdate
)

// planMailRecord decides what to do with one desired mail record given
// the zone's current rows. Rows are matched by zone-relative owner name,
// type and mailRecordToken, so "the SPF record" or "the MX" is found
// whatever its content or however its owner is spelled. Rules, in order:
//
//  1. A CNAME owns its name exclusively (RFC 1034 3.6.2), so nothing is
//     written when the desired record and an existing row at the same
//     name disagree on being a CNAME, or occupy different CNAME slots.
//  2. A managed row in the slot is the panel's own: it is updated to the
//     desired content, TTL and priority when they drift.
//  3. Any other row in the slot is the tenant's. The panel neither
//     rewrites it nor publishes a competing record next to it.
//  4. An empty slot gets the desired record, marked managed.
//
// For a create the returned record is want, marked managed; for an update
// it is the existing managed row carrying the desired fields.
func planMailRecord(domain string, current []models.DnsRecord, want models.DnsRecord) (mailRecordAction, models.DnsRecord) {
	want.Managed = true
	wantType := dnsRecordType(want.Type)
	wantName := zoneOwner(want.Name, domain)
	probe := want
	probe.Name = wantName
	token := mailRecordToken(probe)

	var managed *models.DnsRecord
	cnameConflict, tenantInSlot := false, false
	for i := range current {
		existing := &current[i]
		owner := zoneOwner(existing.Name, domain)
		if owner != wantName {
			continue
		}
		probe := *existing
		probe.Name = owner
		existingType := dnsRecordType(existing.Type)
		sameSlot := existingType == wantType && mailRecordToken(probe) == token
		if (existingType == "CNAME" || wantType == "CNAME") && !sameSlot {
			cnameConflict = true
			continue
		}
		if !sameSlot {
			continue
		}
		if !existing.Managed {
			tenantInSlot = true
			continue
		}
		if managed == nil {
			managed = existing
		}
	}

	switch {
	case cnameConflict:
		return mailRecordKeep, models.DnsRecord{}
	case managed != nil:
		if managed.Type == want.Type && managed.Name == want.Name &&
			managed.Content == want.Content && managed.TTL == want.TTL &&
			managed.Priority == want.Priority {
			return mailRecordKeep, models.DnsRecord{}
		}
		updated := *managed
		updated.Type = want.Type
		updated.Name = want.Name
		updated.Content = want.Content
		updated.TTL = want.TTL
		updated.Priority = want.Priority
		return mailRecordUpdate, updated
	case tenantInSlot:
		return mailRecordKeep, models.DnsRecord{}
	default:
		return mailRecordCreate, want
	}
}

func pruneObsoleteMTASTSRecords(ctx context.Context, records *repo.DnsRecordRepo, current, desired []models.DnsRecord) ([]models.DnsRecord, bool, error) {
	keep, obsolete := partitionObsoleteMTASTSRecords(current, desired)
	changed := false
	for _, record := range obsolete {
		if err := records.Delete(ctx, record.ID); err != nil {
			return nil, false, fmt.Errorf("delete obsolete mail DNS %s %s: %w", record.Type, record.Name, err)
		}
		changed = true
	}
	return keep, changed, nil
}

func partitionObsoleteMTASTSRecords(current, desired []models.DnsRecord) ([]models.DnsRecord, []models.DnsRecord) {
	desiredKeys := make(map[string]int)
	for _, record := range desired {
		if isPanelMTASTSRecord(record) {
			desiredKeys[dnsRecordIdentity(record)]++
		}
	}

	keep := make([]models.DnsRecord, 0, len(current))
	var obsolete []models.DnsRecord
	for _, record := range current {
		// Only rows the panel published are retracted. A tenant's own
		// MTA-STS policy (often a hosted policy host) is theirs to keep.
		if !record.Managed || !isPanelMTASTSRecord(record) {
			keep = append(keep, record)
			continue
		}
		key := dnsRecordIdentity(record)
		if desiredKeys[key] > 0 {
			desiredKeys[key]--
			keep = append(keep, record)
			continue
		}
		obsolete = append(obsolete, record)
	}
	return keep, obsolete
}

func dnsRecordIdentity(record models.DnsRecord) string {
	return strings.Join([]string{
		dnsRecordType(record.Type),
		dnsRecordOwner(record.Name),
		record.Content,
		strconv.Itoa(record.TTL),
		strconv.Itoa(record.Priority),
	}, "\x00")
}

func isPanelMTASTSRecord(record models.DnsRecord) bool {
	switch mailRecordToken(record) {
	case "a:mta-sts", "aaaa:mta-sts", "txt:mta-sts":
		return true
	default:
		return false
	}
}

// Tenant records occupy the same protocol slot even when their provider,
// priority, port or reporting address differs from the panel's defaults.
// Ownership comes from Managed, not from matching panel-generated content.
func mailRecordToken(r models.DnsRecord) string {
	typ, name := dnsRecordType(r.Type), dnsRecordOwner(r.Name)
	if typ == "MX" {
		return "mx"
	}
	if typ == "CNAME" && (name == "autoconfig" || name == "autodiscover") {
		return "cname:" + name
	}
	if (typ == "A" || typ == "AAAA") && (name == "mail" || name == mtaSTSHostLabel) {
		return strings.ToLower(typ) + ":" + name
	}
	if typ == "SRV" {
		if _, ok := mailDiscoverySRVOwnerSet[name]; ok {
			return "srv:" + name
		}
	}
	if typ == "TXT" {
		r.Content = mailTXTValue(r.Content)
		content := strings.ToLower(r.Content)
		firstTag, _, _ := strings.Cut(content, ";")
		firstTag = strings.TrimSpace(firstTag)
		switch {
		case content == "v=spf1" || strings.HasPrefix(content, "v=spf1 "):
			return "txt:spf"
		case name == "_dmarc" && firstTag == "v=dmarc1":
			return "txt:dmarc"
		case strings.HasSuffix(name, "._domainkey"):
			return "txt:dkim"
		case name == "_smtp._tls" && firstTag == "v=tlsrptv1":
			return "txt:tlsrpt"
		case name == mtaSTSTXTOwner && firstTag == "v=stsv1":
			return "txt:mta-sts"
		case (name == "_caldavs._tcp" || name == "_carddavs._tcp") && strings.HasPrefix(content, "path="):
			return "txt:davpath:" + name
		}
	}
	return typ + ":" + name + ":" + r.Content
}

// DNS TXT character strings concatenate without separators. Decode DNS
// escapes too, so splitting or escaping a version tag does not hide its slot.
func mailTXTValue(content string) string {
	raw := strings.TrimSpace(content)
	if !strings.HasPrefix(raw, `"`) {
		return raw
	}
	var out strings.Builder
	for rest := raw; rest != ""; rest = strings.TrimSpace(rest) {
		if rest[0] != '"' {
			return raw
		}
		rest = rest[1:]
		for {
			if rest == "" {
				return raw
			}
			ch := rest[0]
			rest = rest[1:]
			if ch == '"' {
				break
			}
			if ch == '\\' {
				if rest == "" {
					return raw
				}
				ch = rest[0]
				if ch >= '0' && ch <= '9' {
					if len(rest) < 3 {
						return raw
					}
					value, err := strconv.ParseUint(rest[:3], 10, 8)
					if err != nil {
						return raw
					}
					ch = byte(value)
					rest = rest[3:]
				} else {
					rest = rest[1:]
				}
			}
			out.WriteByte(ch)
		}
	}
	return out.String()
}

// zoneOwner returns a record's owner name relative to the zone apex, so
// "@", the apex written as "example.com." and any case variant compare
// equal, as do "mail" and "mail.example.com.". As in a zone file, only a
// name with a trailing dot is absolute; "mail.example.com" is relative.
func zoneOwner(name, domain string) string {
	owner := strings.ToLower(strings.TrimSpace(name))
	if owner == "" || owner == "@" {
		return "@"
	}
	absolute, ok := strings.CutSuffix(owner, ".")
	if !ok {
		return owner
	}
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if absolute == domain {
		return "@"
	}
	if relative, ok := strings.CutSuffix(absolute, "."+domain); ok {
		return relative
	}
	return absolute
}

func dnsRecordType(typ string) string {
	return strings.ToUpper(strings.TrimSpace(typ))
}

func dnsRecordOwner(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}
