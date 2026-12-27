package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protowire"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/metrics"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// AgentPushHooks translates high-level panel events into targeted
// gRPC ApplyChange calls against the owning agent. It lives next to
// DNSHooks and subscribes via the same EventDispatcher so handlers
// stay thin — a mutating handler only has to emit an Event, and the
// agent-side propagation happens here.
//
// Compared to the legacy NodePushService.TriggerPushForAccount (which
// serialises full tenant state on every change), this does one small
// idempotent RPC per user action: a fresh operation_id per change,
// the agent dedupes retries, and failures are logged but do not
// block the caller. The full-state push path still exists for bulk
// reconciliation, but per-change mutations should flow through here.
type AgentPushHooks struct {
	pusher        agentChangePusher
	accounts      *repo.AccountRepo
	domains       *repo.DomainRepo
	redirects     *repo.DomainRedirectRepo
	siteRules     *repo.DomainSiteRuleRepo
	protected     *repo.ProtectedDirectoryRepo
	errorPages    *repo.DomainErrorPageRepo
	hotlink       *repo.DomainHotlinkRepo
	ipRules       *repo.DomainIPRuleRepo
	dirIndexRules *repo.DomainDirectoryIndexRuleRepo
	staticSites   *repo.StaticSiteRepo
	revisions     *repo.StaticRevisionsRepo
	forwarders    *repo.EmailForwarderRepo
	plans         *repo.PlanRepo
	ips           *repo.NodeIPRepo
	dnsZones      *repo.DnsZoneRepo
	dnsRecords    *repo.DnsRecordRepo
	// dbClusters routes database events to Patroni HA cluster members.
	// nil keeps the legacy behaviour: every database event goes to the
	// account's node_id. Wired via WithDBClusters.
	dbClusters *repo.DbClusterRepo
	logger     *slog.Logger
	// mailDNS auto-provisions MX/SPF/DKIM/DMARC after the first
	// email account on a domain is pushed to the agent. nil means
	// "skip auto-config" — wired via WithMailDNS so the
	// constructor stays compatible with existing tests that don't
	// care about the mail flow.
	mailDNS *MailDNSAutoConfig
	// repairReplay marks the hooks a repair replays through: mail DNS
	// runs only for the domains the repair owes it.
	repairReplay bool

	// repair re-sends an account's current state after a background push
	// failed in transport. nil leaves recovery to the orphan scan.
	repair *AccountRepairer

	// spawn controls how the background push is dispatched. Defaults
	// to `go fn()` in production so the event emitter (which runs
	// inside the HTTP handler) does not block on agent round-trips.
	// Tests override to run inline so assertions can observe the
	// resulting ApplyChange call without racing against a goroutine.
	spawn func(fn func())

	// Shared with DNS hooks on the dispatcher so all resource deliveries
	// wait before taking a connection or an account row lock.
	resourceTurns *resourceGate

	// pushTimeout bounds a single push attempt (dial + retries +
	// per-call timeouts combined). Detached from the request context
	// so the push outlives the HTTP response. DefaultRetryPolicy
	// needs ~30s worst case; leave headroom for slow networks.
	pushTimeout time.Duration

	// keyring unwraps sealed custom SSL bytes at push time, decrypting
	// with the primary then the previous key during an ENCRYPTION_KEY
	// rotation. Custom SSL pushes fail when the keyring is unconfigured.
	keyring *crypto.Keyring

	// resolver computes the effective whitelabel branding for a tenant
	// account (reseller-or-owner cascade, capability-gated) so the
	// agent can render a branded "account suspended" placeholder page.
	// nil means "push tenants without branding" — the agent then falls
	// back to a generic page. Wired via WithWhitelabelResolver.
	resolver *WhitelabelResolver
}

type agentChangePusher interface {
	PushWithRetry(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error)
}

// NewAgentPushHooks builds the hook set with every reader a push needs,
// all on db. A Domain push replaces the agent's stored Domain, so a hook
// set missing one reader would strip that state from every domain it
// pushes; wiring them here keeps any caller from building one. keyring
// unseals custom SSL material; custom SSL requires a configured keyring.
// Nil logger falls back to slog.Default so the hook can log failures.
func NewAgentPushHooks(pusher *ApplyChangePusher, db *sql.DB, keyring *crypto.Keyring, logger *slog.Logger) *AgentPushHooks {
	if logger == nil {
		logger = slog.Default()
	}
	return &AgentPushHooks{
		pusher:        pusher,
		accounts:      repo.NewAccountRepo(db),
		domains:       repo.NewDomainRepo(db),
		redirects:     repo.NewDomainRedirectRepo(db),
		siteRules:     repo.NewDomainSiteRuleRepo(db),
		protected:     repo.NewProtectedDirectoryRepo(db),
		errorPages:    repo.NewDomainErrorPageRepo(db),
		hotlink:       repo.NewDomainHotlinkRepo(db),
		ipRules:       repo.NewDomainIPRuleRepo(db),
		dirIndexRules: repo.NewDomainDirectoryIndexRuleRepo(db),
		staticSites:   repo.NewStaticSiteRepo(db),
		revisions:     repo.NewStaticRevisionsRepo(db),
		forwarders:    repo.NewEmailForwarderRepo(db),
		plans:         repo.NewPlanRepo(db),
		ips:           repo.NewNodeIPRepo(db),
		dnsZones:      repo.NewDnsZoneRepo(db),
		dnsRecords:    repo.NewDnsRecordRepo(db),
		keyring:       keyring,
		logger:        logger,
		spawn: func(fn func()) {
			go fn()
		},
		pushTimeout:   45 * time.Second,
		resourceTurns: newResourceGate(), // the dispatcher's once registered
	}
}

// WithSpawn lets tests substitute the goroutine dispatch with
// synchronous execution. Not called from production code.
func (h *AgentPushHooks) WithSpawn(spawn func(fn func())) {
	if spawn != nil {
		h.spawn = spawn
	}
}

// WithMailDNS attaches the MailDNSAutoConfig used by onEmailCreated
// to populate MX/SPF/DKIM/DMARC after the first email lands on a
// domain. Wired in cmd/server/main.go after both AgentPushHooks
// and MailDNSAutoConfig are constructed (they share the same
// EventDispatcher and pusher; circular construction avoided by
// late-binding here).
func (h *AgentPushHooks) WithMailDNS(m *MailDNSAutoConfig) { h.mailDNS = m }

// WithRepair schedules a repair of the account whenever a background push
// for it fails in transport: the agent may still apply the change, or lose
// it in a restart, and the panel would otherwise never send it again.
func (h *AgentPushHooks) WithRepair(r *AccountRepairer) { h.repair = r }

// WithWhitelabelResolver attaches the resolver used to populate each
// pushed tenant's effective whitelabel branding (for the agent's branded
// suspended-account page). Optional: unset leaves branding nil, and the
// agent renders a generic page. Wired in the live-server call sites where
// a *sql.DB is available (service.NewWhitelabelResolver(db)).
func (h *AgentPushHooks) WithWhitelabelResolver(r *WhitelabelResolver) { h.resolver = r }

// brandingFor resolves the effective whitelabel branding for an account
// and maps it to the agent proto. Non-fatal by design: a nil resolver,
// any lookup error, or no resolved settings all yield nil, which the
// agent treats as "render the generic suspended page".
func (h *AgentPushHooks) brandingFor(ctx context.Context, accountID uuid.UUID) *agentv1.TenantBranding {
	return resolveTenantBranding(ctx, h.resolver, accountID, h.logger)
}

// resolveTenantBranding maps a resolver's EffectiveForAccount result to
// the TenantBranding proto carried on tenant pushes so the agent can
// render the branded suspended page. Shared by AgentPushHooks (per-event
// pushes) and NodePushService (full-state resync) so both paths present
// identical branding. Non-fatal: a nil resolver, any lookup error, or no
// resolved settings all yield nil (agent renders the generic page).
func resolveTenantBranding(ctx context.Context, resolver *WhitelabelResolver, accountID uuid.UUID, logger *slog.Logger) *agentv1.TenantBranding {
	if resolver == nil {
		return nil
	}
	s, err := resolver.EffectiveForAccount(ctx, accountID)
	if err != nil {
		if logger != nil {
			logger.Warn("agent push: whitelabel branding lookup failed; pushing tenant without branding",
				"account_id", accountID, "error", err)
		}
		return nil
	}
	if s == nil {
		return nil
	}
	return &agentv1.TenantBranding{
		BrandName:    s.BrandName,
		LogoUrl:      s.LogoURL,
		PrimaryColor: s.PrimaryColor,
		ContactEmail: s.ContactEmail,
		ContactUrl:   s.ContactURL,
	}
}

// WithDBClusters enables cluster-aware database routing. When set, a
// database event for an account placed on a cluster (matching engine) is
// pushed to every cluster member; otherwise it falls back to the
// account's node_id. nil (the default) keeps node-local routing.
func (h *AgentPushHooks) WithDBClusters(r *repo.DbClusterRepo) { h.dbClusters = r }

// RegisterAgentPushHooks wires the hook methods onto the dispatcher.
// Pair with NewAgentPushHooks at startup.
func RegisterAgentPushHooks(d *EventDispatcher, h *AgentPushHooks) {
	h.resourceTurns = d.resourceTurns
	d.On(EventDomainCreated, h.orderedSiteHandler(h.onDomainCreated))
	d.On(EventDomainDeleted, h.resourceHandler(h.trackDomain(h.onDomainDeleted)))
	d.On(EventDomainUpdated, h.orderedSiteHandler(h.onDomainSSLChanged))
	// A mail-policy (MTA-STS mode) change pushes the same domain
	// UPDATE so the agent re-renders the policy host + manifest.
	d.On(EventDomainMailPolicyChanged, h.orderedSiteHandler(h.onDomainSSLChanged))
	d.On(EventDomainSSLChanged, h.orderedSiteHandler(h.onDomainSSLChanged))
	d.On(EventDomainOwnershipVerified, h.resourceHandler(h.trackDomain(h.onDomainOwnershipVerified)))
	d.On(EventDomainOwnershipWithdrawn, h.resourceHandler(h.trackDomain(h.onDomainSSLChanged)))
	d.On(EventEmailCreated, h.resourceHandler(h.onEmailCreated))
	d.On(EventEmailUpdated, h.resourceHandler(h.onEmailUpdated))
	d.On(EventEmailDeleted, h.resourceHandler(h.onEmailDeleted))
	d.On(EventSubdomainCreated, h.resourceHandler(h.onSubdomainCreated))
	d.On(EventSubdomainDeleted, h.resourceHandler(h.onSubdomainDeleted))
	d.On(EventEmailForwarderCreated, h.resourceHandler(h.onForwarderCreated))
	d.On(EventEmailForwarderUpdated, h.resourceHandler(h.onForwarderUpdated))
	d.On(EventEmailForwarderDeleted, h.resourceHandler(h.onForwarderDeleted))
	d.On(EventTenantStatusChanged, h.resourceHandler(h.onTenantStatusChanged))
	d.On(EventTenantDeleted, h.onTenantDeleted)
	d.On(EventAccountUpdated, h.resourceHandler(h.onAccountUpdated))
	d.On(EventAccountCreated, h.orderedSiteHandler(h.onAccountCreated))
	d.On(EventDomainDnsChanged, h.onDomainDnsChanged)
	d.On(EventDatabaseCreated, h.resourceHandler(h.onDatabaseCreated))
	d.On(EventDatabaseUpdated, h.resourceHandler(h.onDatabaseUpdated))
	d.On(EventDatabaseDeleted, h.resourceHandler(h.onDatabaseDeleted))
	d.On(EventDatabaseUserCreated, h.resourceHandler(h.onDatabaseUserCreated))
	d.On(EventDatabaseUserUpdated, h.resourceHandler(h.onDatabaseUserUpdated))
	d.On(EventDatabaseUserDeleted, h.resourceHandler(h.onDatabaseUserDeleted))
	d.On(EventCronJobCreated, h.resourceHandler(h.onCronJobCreated))
	d.On(EventCronJobUpdated, h.resourceHandler(h.onCronJobUpdated))
	d.On(EventCronJobDeleted, h.resourceHandler(h.onCronJobDeleted))
}

// onDatabaseCreated fires an ApplyChange(CREATE Database) at the
// owning node. Carries name + engine + username + password — the
// transient password is needed by the agent's MultiEngine DB
// provisioner to create the database user on MySQL/PostgreSQL. The
// panel does not persist the password; subscribers that retry must
// re-read the credential from the event, not from DB state.
func (h *AgentPushHooks) onDatabaseCreated(ctx context.Context, e Event) {
	h.pushDatabase(ctx, e, agentv1.ChangeType_CREATE)
}

// onDatabaseUpdated fires an ApplyChange(UPDATE Database). Password rotation
// carries the same full Database payload as CREATE; the panel still does not
// persist the plaintext password after the event is emitted.
func (h *AgentPushHooks) onDatabaseUpdated(ctx context.Context, e Event) {
	h.pushDatabase(ctx, e, agentv1.ChangeType_UPDATE)
}

func (h *AgentPushHooks) pushDatabase(ctx context.Context, e Event, ct agentv1.ChangeType) {
	if e.Database == nil {
		return
	}
	targets, ok := h.dbTargets(ctx, e.AccountID, e.Database.Engine)
	if !ok {
		return
	}
	// Build a fresh ChangeRequest per target: PushWithRetry stamps
	// OperationId on the request, so a shared pointer across concurrent
	// member dispatches would race.
	for _, nodeID := range targets {
		req := &agentv1.ChangeRequest{
			TenantId: e.AccountID.String(),
			Type:     ct,
			Change: &agentv1.ChangeRequest_Database{Database: &agentv1.Database{
				Name:     e.Database.Name,
				Engine:   e.Database.Engine,
				Username: e.Database.Username,
				Password: e.DatabasePassword,
			}},
		}
		h.dispatch(ctx, nodeID, req)
	}
}

// onDatabaseDeleted fires an ApplyChange(DELETE Database). Only the
// name identifies the resource at the agent — engine and username
// are irrelevant to a delete.
func (h *AgentPushHooks) onDatabaseDeleted(ctx context.Context, e Event) {
	if e.Database == nil {
		return
	}
	targets, ok := h.dbTargets(ctx, e.AccountID, e.Database.Engine)
	if !ok {
		return
	}
	for _, nodeID := range targets {
		req := &agentv1.ChangeRequest{
			TenantId: e.AccountID.String(),
			Type:     agentv1.ChangeType_DELETE,
			Change: &agentv1.ChangeRequest_Database{Database: &agentv1.Database{
				Name: e.Database.Name,
			}},
		}
		h.dispatch(ctx, nodeID, req)
	}
}

func (h *AgentPushHooks) onDatabaseUserCreated(ctx context.Context, e Event) {
	h.pushDatabaseUser(ctx, e, agentv1.ChangeType_CREATE)
}

func (h *AgentPushHooks) onDatabaseUserUpdated(ctx context.Context, e Event) {
	h.pushDatabaseUser(ctx, e, agentv1.ChangeType_UPDATE)
}

func (h *AgentPushHooks) onDatabaseUserDeleted(ctx context.Context, e Event) {
	h.pushDatabaseUser(ctx, e, agentv1.ChangeType_DELETE)
}

func (h *AgentPushHooks) pushDatabaseUser(ctx context.Context, e Event, ct agentv1.ChangeType) {
	if e.DatabaseUser == nil {
		return
	}
	targets, ok := h.dbTargets(ctx, e.AccountID, e.DatabaseUser.Engine)
	if !ok {
		return
	}
	for _, nodeID := range targets {
		user := databaseUserProto(e.DatabaseUser, e.DatabaseUserPassword)
		if ct == agentv1.ChangeType_DELETE {
			user = &agentv1.DatabaseUser{
				Username: e.DatabaseUser.Username,
				Engine:   e.DatabaseUser.Engine,
			}
		}
		req := &agentv1.ChangeRequest{
			TenantId: e.AccountID.String(),
			Type:     ct,
			Change:   &agentv1.ChangeRequest_DatabaseUser{DatabaseUser: user},
		}
		h.dispatch(ctx, nodeID, req)
	}
}

func databaseUserProto(user *models.DatabaseUser, password string) *agentv1.DatabaseUser {
	out := &agentv1.DatabaseUser{
		Username: user.Username,
		Engine:   user.Engine,
		Password: password,
	}
	for _, grant := range user.Grants {
		out.Grants = append(out.Grants, &agentv1.DatabaseGrant{
			DatabaseName: grant.DatabaseName,
			Privileges:   append([]string(nil), grant.Privileges...),
		})
	}
	return out
}

func (h *AgentPushHooks) onCronJobCreated(ctx context.Context, e Event) {
	h.pushCronJob(ctx, e, agentv1.ChangeType_CREATE)
}

func (h *AgentPushHooks) onCronJobUpdated(ctx context.Context, e Event) {
	h.pushCronJob(ctx, e, agentv1.ChangeType_UPDATE)
}

func (h *AgentPushHooks) onCronJobDeleted(ctx context.Context, e Event) {
	h.pushCronJob(ctx, e, agentv1.ChangeType_DELETE)
}

func (h *AgentPushHooks) pushCronJob(ctx context.Context, e Event, ct agentv1.ChangeType) {
	if e.CronJob == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	job := cronJobProto(e.CronJob)
	if ct == agentv1.ChangeType_DELETE {
		job = &agentv1.CronJob{Id: e.CronJob.ID.String()}
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     ct,
		Change:   &agentv1.ChangeRequest_CronJob{CronJob: job},
	}
	h.dispatch(ctx, nodeID, req)
}

func cronJobProto(job *models.CronJob) *agentv1.CronJob {
	if job == nil {
		return nil
	}
	return &agentv1.CronJob{
		Id:       job.ID.String(),
		Schedule: job.Schedule,
		Command:  job.Command,
		Comment:  job.Comment,
		Enabled:  job.Enabled,
	}
}

// The agent replaces the whole domain on UPDATE, including its DNS
// records. Both the publisher and event subscribers need the same fresh
// domain as an ordinary site edit.
func (h *AgentPushHooks) onDomainDnsChanged(ctx context.Context, e Event) {
	h.domainHandler(h.onDomainSSLChanged)(ctx, e)
}

// PushDomainDNS pushes the domain's current DNS to its account's node and
// waits for the agent's answer. It returns an error unless the agent
// applied the change, so a transport success alone never counts.
// A rejection carries the agent's reason, for example the domain it does
// not have yet.
func (h *AgentPushHooks) PushDomainDNS(ctx context.Context, d *models.Domain) error {
	ctx, result := SynchronousAgentPushes(ctx)
	e := Event{Type: EventDomainDnsChanged, AccountID: d.AccountID, Domain: d}
	h.onDomainDnsChanged(ctx, e)
	err := result()
	var rejected *agentRejection
	if errors.As(err, &rejected) && rejected.message != "" {
		return fmt.Errorf("%w: %s", err, rejected.message)
	}
	return err
}

// DnsRecordsToProto converts panel rows into the agent's flat record
// shape. MX and SRV records embed their Priority inside Data — the
// agent proto has no dedicated priority field and the Knot provisioner
// expects the RFC "<priority> <target>" form in the rdata column.
// A priority-zero row that already carries the complete rdata is sent as it
// is, so it does not get a second priority. Exported so unit tests can
// cover the conversion without a full DB fixture.
func DnsRecordsToProto(records []models.DnsRecord) []*agentv1.DNSRecord {
	out := make([]*agentv1.DNSRecord, 0, len(records))
	for _, r := range records {
		ttl := r.TTL
		if ttl < 0 {
			ttl = 0
		}
		out = append(out, &agentv1.DNSRecord{
			Name: r.Name,
			Type: r.Type,
			Data: dnsRecordData(&r),
			Ttl:  uint32(ttl),
		})
	}
	return out
}

// DefaultRuntime / DefaultRuntimeVersion are the fallback runtime
// the panel hands to the agent when an Account model carries no
// runtime. Every stored row has one (the column default matches
// these values), so in practice the fallback only fires when an
// Account model is constructed in memory without those fields
// populated. PHP 8.5 is the default because Ubuntu 26.04 ships no
// other PHP and every other supported distro can install it.
const (
	DefaultRuntime        = "php"
	DefaultRuntimeVersion = "8.5"
)

// buildRuntimeConfig translates the account's stored runtime into
// the agent's RuntimeConfig proto. The check IN constraint on
// accounts.runtime_name is enforced at the DB layer, so no extra
// validation here. The DB defaults to 'php' / '8.5'; the empty-
// string fallback only matters for in-memory Account fixtures.
func buildRuntimeConfig(acct *models.Account) *agentv1.RuntimeConfig {
	if acct == nil {
		return &agentv1.RuntimeConfig{Runtime: DefaultRuntime, Version: DefaultRuntimeVersion}
	}
	if acct.Kind == models.KindStatic {
		return &agentv1.RuntimeConfig{Runtime: "static"}
	}
	name := acct.RuntimeName
	if name == "" {
		name = DefaultRuntime
	}
	version := acct.RuntimeVersion
	if version == "" {
		version = DefaultRuntimeVersion
	}
	cfg := &agentv1.RuntimeConfig{Runtime: name, Version: version}
	// php.ini overrides ride via RuntimeConfig.settings → FPM pool
	// php_admin_value lines. Skip empty to keep agent defaults.
	if len(acct.PHPIniOverrides) > 0 {
		cfg.Settings = make(map[string]string, len(acct.PHPIniOverrides))
		for k, v := range acct.PHPIniOverrides {
			cfg.Settings[k] = v
		}
	}
	return cfg
}

// onAccountCreated fires an ApplyChange(CREATE Tenant) at the owning
// node when an account is provisioned. Replaces the legacy full-state
// TriggerPushForAccount path: one targeted RPC carrying id + username +
// status + plan-derived limits + runtime + any initial domain creates
// the tenant on the agent without serialising every account on the node.
//
// Behaviour differs from onAccountUpdated in two places:
//   - No-plan accounts still push (with nil Limits). For UPDATE the
//     worry is clobbering existing limits; for CREATE the alternative
//     is not creating the tenant at all, which is strictly worse.
//   - Account.Domain (populated when CreateAccount provisioned an
//     initial domain in the same call) travels nested inside the
//     Tenant payload so the agent's web provisioner sees the vhost on
//     the initial sync pass rather than waiting for a follow-up
//     Domain CREATE. DNSHooks still handles the DNS zone separately.
//
// Runtime defaults to php/8.5 (DefaultRuntime, DefaultRuntimeVersion).
// Without this the agent would never know to start the per-tenant
// php-fpm pool, the runtime provisioner would no-op, and the nginx
// vhost would render as `IsStatic: true` — every dynamic request
// 404s, exactly the failure mode caught during the first live
// smoke test.
func (h *AgentPushHooks) onAccountCreated(ctx context.Context, e Event) {
	if e.Account == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}

	username := ""
	if e.User != nil {
		username = e.User.Username
	}
	req, err := h.TenantCreateRequest(ctx, e.AccountID, e.Account, username, e.Domain)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: tenant state load failed on account create, skipping push",
			"account_id", e.AccountID, "error", err)
		return
	}
	// Only an event that names its node is sure to be delivered under the
	// account's lock (orderedSiteHandler), where the last message has the
	// last choice. An account created without a node has nothing to send.
	if e.NodeID != nil {
		revisions, err := h.staticRevisions(ctx, e.AccountID)
		if err != nil {
			recordPushError(ctx, err)
			h.logger.Warn("agent push: static revisions lookup failed",
				"account_id", e.AccountID, "error", err)
			return
		}
		req.GetTenant().StaticRevisions = revisions
	}
	h.dispatch(ctx, nodeID, req)
}

// Do not expose the reason for an operator or billing hold. Older agents
// ignore the hint and continue serving their generic unavailable page.
func trafficPause(a *models.Account) bool {
	return a.Status == models.StatusSuspended && !a.BillingHold && a.SuspensionReason == models.SuspensionReasonBandwidth
}

// TenantCreateRequest builds the Tenant CREATE for an account, with
// domain as its initial domain when set. Every Tenant CREATE the panel
// sends goes through here so none can drift. A failed read returns an
// error instead of a request: without its plan the tenant would be
// created with no limits, and without its state the domain would land
// on the agent stripped.
//
// It leaves the choice of static revisions out, and the node keeps the one
// it has. Installers and the resync send the request later and without the
// account's lock; an older choice arriving last would have the node remove
// versions the customer now keeps.
func (h *AgentPushHooks) TenantCreateRequest(ctx context.Context, accountID uuid.UUID, account *models.Account, username string, domain *models.Domain) (*agentv1.ChangeRequest, error) {
	if username == "" {
		return nil, fmt.Errorf("account %s has no tenant username", accountID)
	}
	tenant := &agentv1.Tenant{
		Id:            accountID.String(),
		Username:      username,
		Status:        account.EffectiveStatus(),
		TrafficPaused: trafficPause(account),
		Runtime:       buildRuntimeConfig(account),
		SpamPolicy:    BuildMailSpamPolicy(account),
		Branding:      h.brandingFor(ctx, accountID),
	}
	addrs, err := tenantAddresses(ctx, h.ips, account)
	if err != nil {
		return nil, fmt.Errorf("look up dedicated addresses: %w", err)
	}
	tenant.Addresses = addrs
	if account.PlanID != nil {
		plan, err := h.plans.FindByID(ctx, *account.PlanID)
		if err != nil {
			return nil, fmt.Errorf("look up plan %s: %w", *account.PlanID, err)
		}
		if plan == nil {
			return nil, fmt.Errorf("plan %s was not found", *account.PlanID)
		}
		tenant.Limits = BuildResourceLimits(plan, account)
	}
	if domain != nil {
		dom, err := h.loadDomainProto(ctx, domain)
		if err != nil {
			return nil, err
		}
		tenant.Domains = []*agentv1.Domain{dom}
		if domain.Type == models.DomainTypeParked && dom.GetStaticSite() != nil {
			// The node accepts a parked domain that names a site only when
			// the account holds that site, and this message may create the
			// account, so the site comes first in it. A node that holds the
			// account keeps its own copy of the site.
			site, err := h.siteOfParked(ctx, domain)
			if err != nil {
				return nil, err
			}
			if site.GetStaticSite() == nil {
				// The site stopped being static between the two reads.
				dom.StaticSite = nil
				dom.CanonicalName = ""
			}
			tenant.Domains = []*agentv1.Domain{site, dom}
		}
	}
	return &agentv1.ChangeRequest{
		TenantId: accountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change:   &agentv1.ChangeRequest_Tenant{Tenant: tenant},
	}, nil
}

// staticRevisions is how many earlier versions of its static sites the
// account keeps, or nil when it has no choice; the node then keeps the
// setting it has. Only for a message sent under the account's lock.
func (h *AgentPushHooks) staticRevisions(ctx context.Context, accountID uuid.UUID) (*agentv1.StaticRevisions, error) {
	choice, err := h.revisions.Find(ctx, accountID)
	if err != nil || choice == nil {
		return nil, err
	}
	return &agentv1.StaticRevisions{Keep: choice.Keep()}, nil
}

// siteOfParked loads the message of the site a parked domain names.
func (h *AgentPushHooks) siteOfParked(ctx context.Context, parked *models.Domain) (*agentv1.Domain, error) {
	site, err := h.domains.FindByID(ctx, *parked.AliasTargetDomainID)
	if err != nil {
		return nil, fmt.Errorf("look up the site of %s: %w", parked.Name, err)
	}
	if site == nil {
		return nil, fmt.Errorf("the site of %s was not found", parked.Name)
	}
	return h.loadDomainProto(ctx, site)
}

// onDomainCreated fires an ApplyChange(CREATE Domain) at the node
// owning the tenant. Tenants without an assigned node are skipped
// silently — that matches the pre-migration behaviour (no push when
// the tenant is not yet placed). DNSHooks runs before this handler
// (registration order in router.go) so the zone's initial NS + A
// records already exist in the DB and can travel inside the CREATE
// payload, avoiding a follow-up UPDATE race for bootstrap records.
func (h *AgentPushHooks) onDomainCreated(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	dom, ok := h.buildDomainProto(ctx, e.Domain)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change:   &agentv1.ChangeRequest_Domain{Domain: dom},
	}
	h.dispatch(ctx, nodeID, req)
}

// buildDomainProto assembles the Domain payload shared by every
// domain-carrying push (create, update, dns change, account
// bootstrap), with the DNS records, tenant-managed rules and SSL
// config read fresh.
//
// Returns (_, false) when any read fails. The agent replaces a stored
// Domain wholesale and Knot treats an empty record set as "clear all
// records", so a payload missing one read would wipe the live zone,
// redirects, access rules or custom certificate. The dropped push is
// logged and recorded like any other push failure; Push Config
// re-sends the domain.
func (h *AgentPushHooks) buildDomainProto(ctx context.Context, d *models.Domain) (*agentv1.Domain, bool) {
	dom, err := h.loadDomainProto(ctx, d)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: domain state load failed, skipping push",
			"domain_id", d.ID, "domain", d.Name, "error", err)
		return nil, false
	}
	return dom, true
}

func (h *AgentPushHooks) loadDomainProto(ctx context.Context, d *models.Domain) (*agentv1.Domain, error) {
	records, soaMname, err := h.loadRecordsForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	redirects, err := h.loadRedirectsForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	protected, err := h.loadProtectedDirectoriesForDomain(ctx, d)
	if err != nil {
		return nil, err
	}
	errorPages, err := h.loadErrorPagesForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	hotlink, err := h.loadHotlinkForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	ipRules, err := h.loadIPRulesForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	dirIndexRules, err := h.loadDirectoryIndexRulesForDomain(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	ssl, err := h.buildSSLConfig(ctx, d)
	if err != nil {
		return nil, err
	}
	live, err := h.loadStaticSite(ctx, d)
	if err != nil {
		return nil, err
	}
	// Read from the row, not d: events carry partial models. Until the
	// account proves it owns the domain, its mail goes elsewhere; agents
	// that predate mail_unverified still honour the routing.
	verified, err := h.domains.OwnershipVerified(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	routing := domainMailRoutingProto(d.MailRouting)
	if !verified {
		routing = agentv1.MailRouting_MAIL_ROUTING_REMOTE
	}
	siteRules, canonical, err := h.loadSiteRulesForDomain(ctx, d)
	if err != nil {
		return nil, err
	}
	// Only dedicated static accounts manage names on the site itself.
	// Publishing on a hosting plan keeps the domain's preferred name.
	staticSite := staticSiteProto(d, live)
	var aliases []string
	if staticSite != nil && live.AccountKind == models.KindStatic {
		aliases = live.Aliases
		canonical = live.CanonicalName
	} else if canonical != "" {
		aliases = []string{"www." + d.Name}
	}
	// During a rolling upgrade the 1.6.0 agent still reads StaticSite
	// field 5. The current schema reserves it and reads Domain field 23.
	if staticSite != nil && canonical != "" {
		legacy := protowire.AppendTag(nil, 5, protowire.BytesType)
		staticSite.ProtoReflect().SetUnknown(protowire.AppendString(legacy, canonical))
	}
	return &agentv1.Domain{
		Aliases:              aliases,
		Name:                 d.Name,
		DocumentRoot:         d.DocumentRoot,
		MailRouting:          routing,
		MailUnverified:       !verified,
		SslEnabled:           d.SSLEnabled,
		DnsRecords:           records,
		Redirects:            redirects,
		ProtectedDirectories: protected,
		ErrorPages:           errorPages,
		MtaStsMode:           d.MTASTSMode,
		HotlinkProtection:    hotlink,
		IpAccessRules:        ipRules,
		DirectoryIndexMode:   d.DirectoryIndexMode,
		DirectoryIndexRules:  dirIndexRules,
		PhpVersion:           d.PHPVersion,
		WafMode:              d.WAFMode,
		Ssl:                  ssl,
		SoaMname:             soaMname,
		StaticSite:           staticSite,
		SiteRules:            siteRules,
		CanonicalName:        canonical,
	}, nil
}

// loadSiteRulesForDomain gives the domain's own rules and the name its
// other name redirects to: www.<domain> or the domain itself, or "".
// Header rules keep the order they were added in, grouped by path.
func (h *AgentPushHooks) loadSiteRulesForDomain(ctx context.Context, d *models.Domain) (*agentv1.SiteRules, string, error) {
	rules, err := h.siteRules.ListByDomain(ctx, d.ID)
	if err != nil {
		return nil, "", fmt.Errorf("list site rules: %w", err)
	}
	out := &agentv1.SiteRules{}
	canonical := ""
	headers := map[string]*agentv1.SiteHeaderRule{}
	for _, rule := range rules {
		switch rule.Kind {
		case models.SiteRuleHeader:
			hr := headers[rule.Path]
			if hr == nil {
				hr = &agentv1.SiteHeaderRule{Path: rule.Path}
				headers[rule.Path] = hr
				out.Headers = append(out.Headers, hr)
			}
			hr.Values = append(hr.Values, &agentv1.SiteHeader{Name: rule.Name, Value: rule.Value})
		case models.SiteRuleDeny:
			out.DenyPaths = append(out.DenyPaths, rule.Path)
		case models.SiteRuleFrontController:
			out.FrontControllers = append(out.FrontControllers, &agentv1.FrontController{Path: rule.Path, Script: rule.Value})
		case models.SiteRuleAssetCache:
			out.AssetCache = true
		case models.SiteRuleCanonicalName:
			switch rule.Value {
			case models.CanonicalWWW:
				canonical = "www." + d.Name
			case models.CanonicalApex:
				canonical = d.Name
			}
		}
	}
	return out, canonical, nil
}

// loadStaticSite gives the static site d serves: its own once a version is
// live, or for a parked domain that of its target. Without it the node would
// turn a live static site back into an ordinary domain, so a failed read
// fails the push like any other.
func (h *AgentPushHooks) loadStaticSite(ctx context.Context, d *models.Domain) (*models.LiveStaticSite, error) {
	siteID := d.ID
	if d.Type == models.DomainTypeParked {
		if d.AliasTargetDomainID == nil {
			return nil, nil
		}
		siteID = *d.AliasTargetDomainID
	}
	// A static domain's root is always a site's current link, so other
	// domains, nearly all of a resync, cost no query.
	if !mayServeStaticSite(d.DocumentRoot) {
		return nil, nil
	}
	site, err := h.staticSites.FindLive(ctx, d.AccountID, siteID)
	if err != nil {
		return nil, err
	}
	return site, nil
}

// mayServeStaticSite reports whether root ends in sites/<name>/current.
func mayServeStaticSite(root string) bool {
	folder := models.SiteFolder("", root)
	return path.Base(folder) == "current" && path.Base(path.Dir(path.Dir(folder))) == "sites"
}

// staticSiteProto names site to the node for d, or gives nil when the node
// would refuse it. The node refuses the account's whole message when a
// static domain's root is not its site's current link, or when the site it
// names is not itself served from that link, so both roots must be the
// site's link; they are compared as the panel stores them, relative or
// absolute in the home. A parked domain shows only a main or addon domain.
func staticSiteProto(d *models.Domain, site *models.LiveStaticSite) *agentv1.StaticSite {
	if site == nil {
		return nil
	}
	if d.Type == models.DomainTypeParked && site.Type != models.DomainTypeMain && site.Type != models.DomainTypeAddon {
		return nil
	}
	root := models.StaticDocumentRoot(site.Name)
	if models.SiteFolder(site.HomeDir, d.DocumentRoot) != root || models.SiteFolder(site.HomeDir, site.DocumentRoot) != root {
		return nil
	}
	release := site.ActiveRelease.String()
	if site.Placeholder {
		release = ""
	}
	return &agentv1.StaticSite{
		Placeholder: site.Placeholder,
		SpaMode:     site.SPAMode,
		ReleaseId:   release,
		Site:        site.Name,
	}
}

// loadRecordsForDomain resolves a domain's current DNS records and SOA
// MNAME for inclusion in Create/Update payloads. Returns no records, an
// empty MNAME and no error when the domain has no zone yet (DNS-disabled
// node, domain created without DNSHooks having run the ensureZone
// path); the empty set is the desired state the Knot provisioner then
// applies. The MNAME is the zone's first persisted nameserver, so an
// unapplied fleet nameserver edit does not change existing zones; an
// empty MNAME keeps the agent's own default.
func (h *AgentPushHooks) loadRecordsForDomain(ctx context.Context, domainID uuid.UUID) ([]*agentv1.DNSRecord, string, error) {
	zone, err := h.dnsZones.FindByDomainID(ctx, domainID)
	if err != nil {
		return nil, "", fmt.Errorf("look up DNS zone: %w", err)
	}
	if zone == nil {
		return nil, "", nil
	}
	records, err := h.dnsRecords.ListByZone(ctx, zone.ID)
	if err != nil {
		return nil, "", fmt.Errorf("list DNS records for zone %s: %w", zone.ID, err)
	}
	var soaMname string
	if len(zone.Nameservers) > 0 {
		soaMname = zone.Nameservers[0]
	}
	return DnsRecordsToProto(records), soaMname, nil
}

// onDomainSSLChanged fires an ApplyChange(UPDATE Domain) carrying
// the new ssl_enabled state and the current DNS records. The agent's
// nginx provisioner re-renders the vhost based on ssl_enabled, which
// either inserts a 443 server block referencing the cert (if one
// exists) or removes it; the ACME renewer's next tick picks up the
// new desired state and either issues a cert or stops watching the
// bundle. Domain identification is by name on the agent side.
func (h *AgentPushHooks) onDomainSSLChanged(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	h.pushDomainUpdate(ctx, e, nodeID)
}

func (h *AgentPushHooks) pushDomainUpdate(ctx context.Context, e Event, nodeID uuid.UUID) {
	dom, ok := h.buildDomainProto(ctx, e.Domain)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_UPDATE,
		Change:   &agentv1.ChangeRequest_Domain{Domain: dom},
	}
	h.dispatch(ctx, nodeID, req)
}

func (h *AgentPushHooks) loadRedirectsForDomain(ctx context.Context, domainID uuid.UUID) ([]*agentv1.HTTPRedirect, error) {
	redirects, err := h.redirects.ListByDomain(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("list redirects: %w", err)
	}
	out := make([]*agentv1.HTTPRedirect, 0, len(redirects))
	for _, redirect := range redirects {
		out = append(out, &agentv1.HTTPRedirect{
			SourcePath:   redirect.SourcePath,
			TargetUrl:    redirect.TargetURL,
			StatusCode:   uint32(redirect.StatusCode), // #nosec G115 -- DB check constrains to 301/302/307/308
			PreservePath: redirect.PreservePath,
		})
	}
	return out, nil
}

func (h *AgentPushHooks) loadProtectedDirectoriesForDomain(ctx context.Context, d *models.Domain) ([]*agentv1.ProtectedDirectory, error) {
	// The listing is scoped by owner, so a domain without one would read
	// as having no protected directories at all.
	if d.AccountID == uuid.Nil {
		return nil, fmt.Errorf("domain %s has no owning account", d.ID)
	}
	dirs, err := h.protected.ListByDomain(ctx, d.AccountID, d.ID)
	if err != nil {
		return nil, fmt.Errorf("list protected directories: %w", err)
	}
	out := make([]*agentv1.ProtectedDirectory, 0, len(dirs))
	for _, dir := range dirs {
		// Rows from before the panel checked the node's rules. The node
		// never protected such a folder, and the listing says so.
		if !models.ValidProtectedPath(dir.Path) {
			h.logger.Warn("agent push: leaving out a protected folder the node refuses",
				"domain_id", d.ID, "protected_directory_id", dir.ID)
			continue
		}
		realm := dir.Realm
		if !models.ValidProtectedRealm(strings.TrimSpace(realm)) {
			realm = models.DefaultProtectedRealm
		}
		users := make([]*agentv1.ProtectedDirectoryUser, 0, len(dir.Users))
		for _, user := range dir.Users {
			users = append(users, &agentv1.ProtectedDirectoryUser{
				Username:     user.Username,
				PasswordHash: user.PasswordHash,
			})
		}
		out = append(out, &agentv1.ProtectedDirectory{
			Path:  dir.Path,
			Realm: realm,
			Users: users,
		})
	}
	return out, nil
}

func (h *AgentPushHooks) loadErrorPagesForDomain(ctx context.Context, domainID uuid.UUID) ([]*agentv1.CustomErrorPage, error) {
	pages, err := h.errorPages.ListByDomain(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("list error pages: %w", err)
	}
	out := make([]*agentv1.CustomErrorPage, 0, len(pages))
	for _, page := range pages {
		if !models.ValidDomainErrorPageStatusCode(page.StatusCode) {
			h.logger.Warn("agent push: skipping invalid error page status",
				"domain_id", domainID, "error_page_id", page.ID, "status_code", page.StatusCode)
			continue
		}
		if !models.ValidDomainErrorPageContent(page.ContentHTML) {
			h.logger.Warn("agent push: skipping invalid error page content",
				"domain_id", domainID, "error_page_id", page.ID, "status_code", page.StatusCode,
				"content_bytes", len(page.ContentHTML))
			continue
		}
		out = append(out, &agentv1.CustomErrorPage{
			StatusCode: uint32(page.StatusCode), // #nosec G115 -- validated against 403/404/500 above
			Content:    page.ContentHTML,
		})
	}
	return out, nil
}

func (h *AgentPushHooks) loadHotlinkForDomain(ctx context.Context, domainID uuid.UUID) (*agentv1.HotlinkProtection, error) {
	hp, err := h.hotlink.GetByDomain(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("look up hotlink protection: %w", err)
	}
	if hp == nil {
		return nil, nil
	}
	return &agentv1.HotlinkProtection{
		Enabled:             hp.Enabled,
		AllowedHosts:        hp.AllowedHosts,
		ProtectedExtensions: hp.ProtectedExtensions,
		AllowEmptyReferer:   hp.AllowEmptyReferer,
		RedirectUrl:         hp.RedirectURL,
	}, nil
}

func (h *AgentPushHooks) loadIPRulesForDomain(ctx context.Context, domainID uuid.UUID) ([]*agentv1.IPAccessRule, error) {
	rules, err := h.ipRules.ListByDomain(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("list IP rules: %w", err)
	}
	out := make([]*agentv1.IPAccessRule, 0, len(rules))
	for _, rule := range rules {
		out = append(out, &agentv1.IPAccessRule{Cidr: rule.CIDR, Action: rule.Action})
	}
	return out, nil
}

func (h *AgentPushHooks) loadDirectoryIndexRulesForDomain(ctx context.Context, domainID uuid.UUID) ([]*agentv1.DirectoryIndexRule, error) {
	rules, err := h.dirIndexRules.ListByDomain(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("list directory index rules: %w", err)
	}
	out := make([]*agentv1.DirectoryIndexRule, 0, len(rules))
	for _, rule := range rules {
		out = append(out, &agentv1.DirectoryIndexRule{Path: rule.Path, Mode: rule.Mode})
	}
	return out, nil
}

func domainMailRoutingProto(routing string) agentv1.MailRouting {
	switch routing {
	case models.DomainMailRoutingRemote:
		return agentv1.MailRouting_MAIL_ROUTING_REMOTE
	case models.DomainMailRoutingLocal:
		return agentv1.MailRouting_MAIL_ROUTING_LOCAL
	default:
		return agentv1.MailRouting_MAIL_ROUTING_UNSPECIFIED
	}
}

// A custom certificate must stay custom even when its stored material cannot
// be read. ACME fallback would overwrite working agent state on unrelated edits.
func (h *AgentPushHooks) buildSSLConfig(ctx context.Context, d *models.Domain) (*agentv1.SSLConfig, error) {
	if d.SSLMode != "custom" {
		return &agentv1.SSLConfig{Acme: true}, nil
	}
	if !h.keyring.Configured() {
		return nil, fmt.Errorf("custom SSL encryption key is not configured")
	}
	certEnc, keyEnc, err := h.domains.LoadCustomSSL(ctx, d.ID)
	if err != nil {
		return nil, fmt.Errorf("load custom SSL: %w", err)
	}
	if len(certEnc) == 0 || len(keyEnc) == 0 {
		return nil, fmt.Errorf("custom SSL certificate or key is missing")
	}
	certPlain, err := h.keyring.Decrypt(certEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt custom SSL certificate: %w", err)
	}
	keyPlain, err := h.keyring.Decrypt(keyEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt custom SSL key: %w", err)
	}
	if len(certPlain) == 0 || len(keyPlain) == 0 {
		return nil, fmt.Errorf("custom SSL certificate or key is empty")
	}
	return &agentv1.SSLConfig{CustomCert: certPlain, CustomKey: keyPlain}, nil
}

// onDomainDeleted fires an ApplyChange(DELETE Domain). Only the
// domain name is carried; the agent identifies the resource by
// tenant_id + name.
func (h *AgentPushHooks) onDomainDeleted(ctx context.Context, e Event) {
	if e.Domain == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_DELETE,
		Change: &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{
			Name: e.Domain.Name,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onEmailCreated fires an ApplyChange(CREATE Email). The address is
// reconstructed from (local_part, domain_name) because the agent's
// proto carries the full RFC address rather than split fields;
// QuotaMB is widened to bytes for the same reason.
func (h *AgentPushHooks) onEmailCreated(ctx context.Context, e Event) {
	if e.Email == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	addr, ok := h.emailAddress(ctx, e.Email)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change: &agentv1.ChangeRequest_Email{Email: &agentv1.EmailAccount{
			Address:              addr,
			PasswordHash:         e.Email.PasswordHash,
			QuotaBytes:           uint64(e.Email.QuotaMB) * 1024 * 1024, // #nosec G115 -- QuotaMB is a plan-level int >= 0
			AutoresponderEnabled: e.Email.AutoresponderEnabled,
			AutoresponderSubject: e.Email.AutoresponderSubject,
			AutoresponderBody:    e.Email.AutoresponderBody,
			Filters:              emailFiltersProto(e.Email.Filters),
			LoginSuspended:       e.Email.LoginSuspended,
			IncomingSuspended:    e.Email.IncomingSuspended,
			OutgoingSuspended:    e.Email.OutgoingSuspended,
		}},
	}
	// resourceHandler holds the account lock through this push. Mail DNS
	// needs the DKIM key produced by successful mailbox provisioning, and
	// it locks the account's placement row itself, so it runs once the
	// delivery's account transaction has ended.
	mailDomain := addr[strings.LastIndexByte(addr, '@')+1:]
	pushCtx, result := SynchronousAgentPushes(ctx)
	h.dispatch(pushCtx, nodeID, req)
	if err := result(); err != nil {
		recordPushError(ctx, err)
		if !errors.Is(err, errAgentPushRejected) {
			h.repairMailDNS(ctx, e.AccountID, mailDomain)
		}
		return
	}
	runAfterResourceLock(ctx, func() {
		h.publishMailDNS(ctx, e.AccountID, e.Email.DomainID, nodeID, mailDomain)
	})
}

func (h *AgentPushHooks) publishMailDNS(ctx context.Context, accountID, domainID, nodeID uuid.UUID, mailDomain string) {
	mailDNS := h.mailDNS
	if mailDNS == nil || (h.repairReplay && !repairOwesMailDNS(ctx, mailDomain)) {
		return
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := mailDNS.EnsureForDomain(dnsCtx, accountID, domainID, nodeID)
	recordPushError(ctx, err)
	if err != nil {
		h.repairMailDNS(ctx, accountID, mailDomain)
	} else if h.repairReplay {
		// DNS rows are committed even if their agent push failed. A later
		// domain replay sends current rows without recreating tenant deletions.
		completeRepairMailDNS(ctx, mailDomain)
	} else {
		h.repair.completeMailDNS(accountID, mailDomain)
	}
}

// repairMailDNS hands a mailbox whose create or mail DNS failed to the
// repairer. As for the push itself, a waiting caller owns its recovery.
func (h *AgentPushHooks) repairMailDNS(ctx context.Context, accountID uuid.UUID, domain string) {
	if background, _ := ctx.Value(backgroundPushKey{}).(bool); background {
		h.repair.Schedule(accountID, domain)
	}
}

// onEmailUpdated fires an ApplyChange(UPDATE Email). Password resets and
// quota/status edits use the same full EmailAccount payload as CREATE, but
// do not rerun mail DNS auto-configuration.
func (h *AgentPushHooks) onEmailUpdated(ctx context.Context, e Event) {
	if e.Email == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	addr, ok := h.emailAddress(ctx, e.Email)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_UPDATE,
		Change: &agentv1.ChangeRequest_Email{Email: &agentv1.EmailAccount{
			Address:              addr,
			PasswordHash:         e.Email.PasswordHash,
			QuotaBytes:           uint64(e.Email.QuotaMB) * 1024 * 1024, // #nosec G115 -- QuotaMB is a plan-level int >= 0
			AutoresponderEnabled: e.Email.AutoresponderEnabled,
			AutoresponderSubject: e.Email.AutoresponderSubject,
			AutoresponderBody:    e.Email.AutoresponderBody,
			Filters:              emailFiltersProto(e.Email.Filters),
			LoginSuspended:       e.Email.LoginSuspended,
			IncomingSuspended:    e.Email.IncomingSuspended,
			OutgoingSuspended:    e.Email.OutgoingSuspended,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

func emailFiltersProto(filters []models.EmailFilter) []*agentv1.MailFilter {
	out := make([]*agentv1.MailFilter, 0, len(filters))
	for _, filter := range filters {
		out = append(out, &agentv1.MailFilter{
			Id:          filter.ID,
			Name:        filter.Name,
			Enabled:     filter.Enabled,
			Field:       filter.Field,
			Operator:    filter.Operator,
			Value:       filter.Value,
			Action:      filter.Action,
			Destination: filter.Destination,
		})
	}
	return out
}

// onEmailDeleted fires an ApplyChange(DELETE Email). Only the
// address identifies the resource at the agent — password and quota
// are irrelevant to a delete.
func (h *AgentPushHooks) onEmailDeleted(ctx context.Context, e Event) {
	if e.Email == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	addr, ok := h.emailAddress(ctx, e.Email)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_DELETE,
		Change: &agentv1.ChangeRequest_Email{Email: &agentv1.EmailAccount{
			Address: addr,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onSubdomainCreated fires an ApplyChange(CREATE Subdomain) at the
// owning node. The agent's proto carries the fully-qualified name
// (prefix + "." + parent domain), so we resolve the parent domain
// here rather than forcing the agent to reassemble it. A subdomain
// with an unresolvable parent is skipped rather than propagated
// half-qualified — the reconciler will correct drift on the next
// full-state sync.
func (h *AgentPushHooks) onSubdomainCreated(ctx context.Context, e Event) {
	if e.Subdomain == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	fqdn, ok := h.subdomainFQDN(ctx, e.Subdomain)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change: &agentv1.ChangeRequest_Subdomain{Subdomain: &agentv1.Subdomain{
			Name:         fqdn,
			DocumentRoot: e.Subdomain.DocumentRoot,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onSubdomainDeleted fires an ApplyChange(DELETE Subdomain). Only
// the FQDN identifies the resource at the agent.
func (h *AgentPushHooks) onSubdomainDeleted(ctx context.Context, e Event) {
	if e.Subdomain == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	fqdn, ok := h.subdomainFQDN(ctx, e.Subdomain)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_DELETE,
		Change: &agentv1.ChangeRequest_Subdomain{Subdomain: &agentv1.Subdomain{
			Name: fqdn,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// A failed read must not remove a working route as if the domain
// were known to be unverified.
func (h *AgentPushHooks) forwarderVerified(ctx context.Context, f *models.EmailForwarder) (bool, error) {
	verified, err := h.domains.OwnershipVerified(ctx, f.DomainID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: forwarder domain ownership read failed, skipping push",
			"domain_id", f.DomainID, "error", err)
	}
	return verified, err
}

func (h *AgentPushHooks) onForwarderCreated(ctx context.Context, e Event) {
	if e.Forwarder == nil {
		return
	}
	if verified, err := h.forwarderVerified(ctx, e.Forwarder); err != nil || !verified {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change: &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{
			Source:      e.Forwarder.Source,
			Destination: e.Forwarder.Destination,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onForwarderUpdated adds the new pair before it removes the one it
// replaced, so mail for the source is never left without a route: a
// moment with both is safe, a moment with neither bounces mail. The old
// pair is removed only once the node has accepted the new one; when it
// has not, the old route stays until a repair resync. Delivery clears
// either side that no longer applies (see currentResourceEvent).
func (h *AgentPushHooks) onForwarderUpdated(ctx context.Context, e Event) {
	if e.Forwarder == nil && e.PreviousForwarder == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	removePrevious := func(ctx context.Context) {
		if e.PreviousForwarder == nil {
			return
		}
		h.dispatch(ctx, nodeID, &agentv1.ChangeRequest{
			TenantId: e.AccountID.String(),
			Type:     agentv1.ChangeType_DELETE,
			Change: &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{
				Source:      e.PreviousForwarder.Source,
				Destination: e.PreviousForwarder.Destination,
			}},
		})
	}
	if e.Forwarder == nil {
		removePrevious(ctx)
		return
	}
	verified, err := h.forwarderVerified(ctx, e.Forwarder)
	if err != nil {
		return
	}
	if !verified {
		removePrevious(ctx)
		return
	}
	h.dispatchThen(ctx, nodeID, &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change: &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{
			Source:      e.Forwarder.Source,
			Destination: e.Forwarder.Destination,
		}},
	}, removePrevious)
}

// onDomainOwnershipVerified pushes a newly verified domain again, now with
// its own mail routing, then the forwarders its unverified state withheld,
// and publishes its mail DNS once the node holds them. Each forwarder goes
// through the guarded forwarder hook, so one removed meanwhile stays gone.
func (h *AgentPushHooks) onDomainOwnershipVerified(ctx context.Context, e Event) {
	d := e.Domain // reloaded under the account and domain locks
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	if h.repairReplay {
		// The repair already delivered the domain and its forwarders.
		runAfterResourceLock(ctx, func() {
			h.publishMailDNS(ctx, e.AccountID, d.ID, nodeID, d.Name)
		})
		return
	}
	pushCtx, result := SynchronousAgentPushes(ctx)
	h.pushDomainUpdate(pushCtx, e, nodeID)
	if err := result(); err != nil {
		recordPushError(ctx, err)
		h.repairMailDNS(ctx, e.AccountID, d.Name)
		return
	}
	// Keep the delivery turn but release the transaction before taking
	// each forwarder's account lock. Re-entering the gate would deadlock.
	runAfterResourceLock(ctx, func() {
		forwarders, err := h.forwarders.ListByDomain(ctx, d.ID)
		if err != nil {
			recordPushError(ctx, fmt.Errorf("list verified domain forwarders: %w", err))
			h.repairMailDNS(ctx, e.AccountID, d.Name)
			return
		}
		for i := range forwarders {
			guardResourceEvent(pushCtx, h.accounts, Event{
				Type: EventEmailForwarderCreated, AccountID: e.AccountID, NodeID: &nodeID,
				Forwarder: &forwarders[i],
			}, h.onForwarderCreated)
		}
		if err := result(); err != nil {
			recordPushError(ctx, err)
			h.repairMailDNS(ctx, e.AccountID, d.Name)
			return
		}
		h.publishMailDNS(ctx, e.AccountID, d.ID, nodeID, d.Name)
	})
}

// onForwarderDeleted fires an ApplyChange(DELETE EmailForwarder) for
// the one source and destination pair. A source can forward to several
// destinations, and a DELETE naming only the source removes all of them.
func (h *AgentPushHooks) onForwarderDeleted(ctx context.Context, e Event) {
	if e.Forwarder == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_DELETE,
		Change: &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{
			Source:      e.Forwarder.Source,
			Destination: e.Forwarder.Destination,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// subdomainFQDN resolves prefix + parent-domain into the FQDN the
// agent expects. Returns (_, false) if the parent domain cannot be
// looked up or the prefix is empty — both cases produce a nonsense
// identifier that would only pollute the agent's desired state.
func (h *AgentPushHooks) subdomainFQDN(ctx context.Context, sub *models.Subdomain) (string, bool) {
	if sub.Prefix == "" {
		recordPushError(ctx, fmt.Errorf("subdomain %s has no prefix", sub.ID))
		h.logger.Warn("agent push: subdomain has empty prefix", "subdomain_id", sub.ID, "domain_id", sub.DomainID)
		return "", false
	}
	domain, err := h.domains.FindByID(ctx, sub.DomainID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: parent domain lookup failed for subdomain", "subdomain_id", sub.ID, "domain_id", sub.DomainID, "error", err)
		return "", false
	}
	if domain == nil {
		recordPushError(ctx, fmt.Errorf("subdomain %s has no parent domain", sub.ID))
		return "", false
	}
	return sub.Prefix + "." + domain.Name, true
}

// onAccountUpdated fires an ApplyChange(UPDATE Tenant) carrying the
// current limits derived from the account's plan plus any per-account
// overrides. Used when admin / reseller UpdateAccount handlers mutate
// the plan assignment or the status — the agent merges id + status
// + limits into its stored Tenant without touching domains, emails
// or other sub-state.
//
// Skipped when the account has no assigned plan: we can't compute
// limits without one, and sending a zero-limits Tenant UPDATE would
// be worse than leaving the agent on the previous limits until the
// plan is reassigned.
func (h *AgentPushHooks) onAccountUpdated(ctx context.Context, e Event) {
	if e.Account == nil {
		return
	}
	nodeID, ok := h.tenantNode(ctx, e.AccountID)
	if !ok {
		return
	}
	var plan *models.Plan
	if e.Account.PlanID != nil {
		var err error
		if plan, err = h.plans.FindByID(ctx, *e.Account.PlanID); err != nil {
			recordPushError(ctx, err)
			h.logger.Warn("agent push: plan lookup failed",
				"account_id", e.AccountID, "plan_id", *e.Account.PlanID, "error", err)
			return
		}
	}
	addrs, err := tenantAddresses(ctx, h.ips, e.Account)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: dedicated address lookup failed",
			"account_id", e.AccountID, "error", err)
		return
	}
	revisions, err := h.staticRevisions(ctx, e.AccountID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: static revisions lookup failed",
			"account_id", e.AccountID, "error", err)
		return
	}
	// Without a plan there are no limits to send, and the node keeps those it
	// has. Such an account is sent only for its choice of static revisions.
	if plan == nil && revisions == nil {
		h.logger.Warn("agent push: account has no plan, skipping limits push",
			"account_id", e.AccountID)
		return
	}

	username := ""
	if e.User != nil {
		username = e.User.Username
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_UPDATE,
		Change: &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{
			Id:            e.AccountID.String(),
			Username:      username,
			Status:        e.Account.EffectiveStatus(),
			TrafficPaused: trafficPause(e.Account),
			Limits:        BuildResourceLimits(plan, e.Account),
			SpamPolicy:    BuildMailSpamPolicy(e.Account),
			Branding:      h.brandingFor(ctx, e.AccountID),
			// Carrying Runtime on every UPDATE is safe: the agent's
			// applyTenantChange compares and only restarts the runtime
			// when the value actually differs from stored state, so
			// status-only or limit-only updates are no-ops here.
			Runtime:         buildRuntimeConfig(e.Account),
			Addresses:       addrs,
			StaticRevisions: revisions,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onTenantStatusChanged fires an ApplyChange(UPDATE Tenant) with only
// id + username + status populated — the rest of the tenant state is
// unchanged by a suspend/activate. The agent applies the status
// delta (wiring services up or down) without having to diff a full
// tenant payload. Plan / limit changes go through onAccountUpdated.
func (h *AgentPushHooks) onTenantStatusChanged(ctx context.Context, e Event) {
	if e.Account == nil {
		return
	}
	var nodeID uuid.UUID
	if e.NodeID != nil {
		// Agent-driven enforcement must not follow a tenant to another
		// node after the scoped database transaction has committed.
		nodeID = *e.NodeID
	} else {
		var ok bool
		nodeID, ok = h.tenantNode(ctx, e.AccountID)
		if !ok {
			return
		}
	}
	username := ""
	if e.User != nil {
		username = e.User.Username
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_UPDATE,
		Change: &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{
			Id:            e.AccountID.String(),
			Username:      username,
			Status:        e.Account.EffectiveStatus(),
			TrafficPaused: trafficPause(e.Account),
			// Carry branding on the suspend/activate push so the agent
			// can render the branded "account suspended" placeholder
			// page for this tenant. nil → generic page.
			Branding: h.brandingFor(ctx, e.AccountID),
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// onTenantDeleted fires an ApplyChange(DELETE Tenant) at the node
// owning the tenant. The agent removes the tenant from its desired
// state, the orchestrator's diff promotes it to ToDelete, and every
// provisioner runs Deprovision (drops php-fpm pool, nginx vhost,
// DBs, Maildir, /home). The minimal payload (id + username) matches
// onTenantStatusChanged: the agent identifies the resource by id;
// the rest of the tenant state is irrelevant for a delete.
//
// Idempotent on the agent side: a re-issued DELETE for an
// already-removed tenant returns success rather than erroring,
// matching applyTenantDelete's contract.
func (h *AgentPushHooks) onTenantDeleted(ctx context.Context, e Event) {
	if e.Account == nil {
		return
	}
	var nodeID uuid.UUID
	if e.NodeID != nil {
		nodeID = *e.NodeID
	} else {
		var ok bool
		nodeID, ok = h.tenantNode(ctx, e.AccountID)
		if !ok {
			return
		}
	}
	username := ""
	if e.User != nil {
		username = e.User.Username
	}
	req := &agentv1.ChangeRequest{
		TenantId: e.AccountID.String(),
		Type:     agentv1.ChangeType_DELETE,
		Change: &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{
			Id:       e.AccountID.String(),
			Username: username,
		}},
	}
	h.dispatch(ctx, nodeID, req)
}

// emailAddress resolves the full address the agent expects. Returns
// (_, false) when the owning domain cannot be looked up — we cannot
// propagate a half-qualified identifier safely, and the reconciler
// will correct drift later.
func (h *AgentPushHooks) emailAddress(ctx context.Context, email *models.EmailAccount) (string, bool) {
	// DomainName is denormalised onto some reads but not all. Prefer
	// it when present; otherwise resolve via the domain repo.
	if email.DomainName != "" {
		return email.Address(email.DomainName), true
	}
	domain, err := h.domains.FindByID(ctx, email.DomainID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: domain lookup failed for email", "email_id", email.ID, "domain_id", email.DomainID, "error", err)
		return "", false
	}
	if domain == nil {
		recordPushError(ctx, fmt.Errorf("email %s has no domain", email.ID))
		return "", false
	}
	return email.Address(domain.Name), true
}

// tenantNode resolves the node that currently owns the tenant.
// Returns (_, false) when the account is missing, orphaned, or not
// yet placed on a node.
func (h *AgentPushHooks) tenantNode(ctx context.Context, accountID uuid.UUID) (uuid.UUID, bool) {
	acct, err := h.accounts.FindByID(ctx, accountID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: account lookup failed", "account_id", accountID, "error", err)
		return uuid.UUID{}, false
	}
	if acct == nil || acct.NodeID == nil {
		recordPushError(ctx, fmt.Errorf("account %s has no hosting node", accountID))
		return uuid.UUID{}, false
	}
	return *acct.NodeID, true
}

// dbTargets resolves the node(s) a database event for accountID must be
// dispatched to, given the event's engine. When the account is placed on
// a db cluster whose engine matches the event, every cluster member is a
// target — the agent's leader-guard runs the DDL only on the primary and
// replicas no-op, so pushing identical desired-state to all members is
// safe and failover-correct. Otherwise (no cluster repo wired, no
// cluster pointer, or a cluster of a different engine) it falls back to
// the account's node_id, preserving legacy node-local placement and
// engine-mixed accounts. Returns (_, false) when there is no eligible
// target, including a matching cluster with no registered members.
func (h *AgentPushHooks) dbTargets(ctx context.Context, accountID uuid.UUID, engine string) ([]uuid.UUID, bool) {
	acct, err := h.accounts.FindByID(ctx, accountID)
	if err != nil {
		recordPushError(ctx, err)
		h.logger.Warn("agent push: account lookup failed", "account_id", accountID, "error", err)
		return nil, false
	}
	if acct == nil {
		recordPushError(ctx, fmt.Errorf("database account %s was not found", accountID))
		return nil, false
	}

	clusterEngine := dbClusterEngineForEvent(engine)
	if h.dbClusters != nil && acct.DbClusterID != nil {
		cluster, err := h.dbClusters.FindByID(ctx, *acct.DbClusterID)
		if err != nil {
			recordPushError(ctx, err)
			h.logger.Warn("agent push: db cluster lookup failed", "cluster_id", *acct.DbClusterID, "error", err)
			return nil, false
		}
		if cluster != nil && cluster.Engine == clusterEngine {
			members, err := h.dbClusters.ListMembers(ctx, cluster.ID)
			if err != nil {
				recordPushError(ctx, err)
				h.logger.Warn("agent push: db cluster members lookup failed", "cluster_id", cluster.ID, "error", err)
				return nil, false
			}
			if len(members) == 0 {
				recordPushError(ctx, fmt.Errorf("database cluster %s has no members", cluster.ID))
				// Cluster registered but no members yet: dropping the
				// event is safer than silently writing to node_id (the
				// database is supposed to live on the cluster). The
				// agent reconciler corrects drift once members register.
				h.logger.Warn("agent push: db cluster has no members; dropping database event",
					"cluster_id", cluster.ID, "account_id", accountID)
				return nil, false
			}
			nodeIDs := make([]uuid.UUID, 0, len(members))
			for _, m := range members {
				nodeIDs = append(nodeIDs, m.NodeID)
			}
			return nodeIDs, true
		}
	}

	if acct.NodeID != nil {
		return []uuid.UUID{*acct.NodeID}, true
	}
	recordPushError(ctx, fmt.Errorf("database account %s has no hosting node", accountID))
	return nil, false
}

func dbClusterEngineForEvent(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql", models.DbClusterEngineMariaDB:
		return models.DbClusterEngineMariaDB
	case models.DbClusterEnginePostgreSQL:
		return models.DbClusterEnginePostgreSQL
	default:
		return strings.ToLower(strings.TrimSpace(engine))
	}
}

// dispatch runs HTTP-triggered pushes in the background with a detached
// timeout. Migration contexts wait and collect failures so dependent data
// transfers cannot overtake provisioning.
//
// INVARIANT: callers must invoke Emit only AFTER all DB writes for
// the request have committed. Today's handlers do this because
// repos auto-commit and Emit lands at the end of each handler;
// adding a wrapping BeginTx without moving Emit after Commit would
// reintroduce a goroutine race where this dispatch reads pre-commit
// or rolled-back state. A future transactional outbox would lift the
// constraint by enqueueing in the same tx — tracked as a follow-up.
//
// CRASH GAP: a panel process crash between the DB commit and this
// dispatch, or before a scheduled repair runs, drops the push. The
// orphan scan repairs accounts whose resources the agent does not
// report; a lost update or deletion stays lost until the outbox
// refactor closes the gap.
func (h *AgentPushHooks) dispatch(parent context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) {
	h.dispatchThen(parent, nodeID, req, nil)
}

// dispatchThen is dispatch followed by next, which runs only after the node
// has accepted req, in the same push context.
func (h *AgentPushHooks) dispatchThen(parent context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest, next func(context.Context)) {
	_, synchronous := parent.Value(pushErrorsKey{}).(*pushErrors)
	push := func(base context.Context) {
		ctx, cancel := context.WithTimeout(base, h.pushTimeout)
		defer cancel()
		result, err := h.pusher.PushWithRetry(ctx, nodeID, req, DefaultRetryPolicy())
		if err != nil {
			recordPushError(ctx, err)
			metrics.AgentPush(req.Type.String(), "failed")
			h.logger.Warn("agent push failed",
				"node_id", nodeID,
				"op_id", req.OperationId,
				"tenant_id", req.TenantId,
				"change_type", req.Type.String(),
				"error", err,
			)
			// A waiting caller sees the error and owns recovery, so only a
			// background push hands the account to the repairer.
			background, _ := parent.Value(backgroundPushKey{}).(bool)
			if !synchronous || background {
				if accountID, perr := uuid.Parse(req.TenantId); perr == nil {
					h.repair.Schedule(accountID)
				}
			}
			return
		}
		// PushWithRetry returns (result, nil) when the agent answered
		// with Success=false (e.g. "tenant not found"). The legacy
		// behaviour discarded the result, leaving operators staring at
		// silent panel logs while the agent rejected every push. Surface
		// the agent's message at warn level so the next "why isn't the
		// change applying" debug session takes minutes, not hours.
		if result != nil && !result.Success {
			recordPushError(ctx, newAgentRejection(req.Type, result.Message))
			metrics.AgentPush(req.Type.String(), "rejected")
			h.logger.Warn("agent push rejected",
				"node_id", nodeID,
				"op_id", req.OperationId,
				"tenant_id", req.TenantId,
				"change_type", req.Type.String(),
				"agent_message", result.Message,
			)
			return
		}
		metrics.AgentPush(req.Type.String(), "ok")
		if next != nil {
			next(base)
		}
	}
	switch {
	case synchronous:
		push(parent)
	case deferAgentPush(parent, h.spawn, push):
		// Runs with the caller's ordered batch.
	default:
		h.spawn(func() { push(context.Background()) })
	}
}

// InlineSpawn is a helper tests use to run push callbacks
// synchronously. Wrap a sync.WaitGroup around it to await
// completion.
func InlineSpawn(wg *sync.WaitGroup) func(func()) {
	return func(fn func()) {
		if wg != nil {
			wg.Add(1)
		}
		defer func() {
			if wg != nil {
				wg.Done()
			}
		}()
		fn()
	}
}
