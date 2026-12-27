package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// NodePushService re-emits the panel's account / domain / email /
// subdomain / forwarder / cron events for every account on a
// node, driving the AgentPushHooks subscriber chain that does the
// gRPC ApplyChange calls. Used by the admin "Push Config" handler
// to recover orphaned sub-resources (events that fired before the
// agent had the parent tenant in DesiredState) and to bring a
// freshly-bootstrapped node up to the panel's current view of the
// world without per-row operator action.
//
// The legacy HTTP /api/sync push path was retired with the
// SyncState migration: agents speak gRPC mTLS and the JSON shape
// here had drifted away from agentv1.DesiredState. Re-emitting
// events reuses the same handlers panel hits on live mutations,
// so the resync stays in lockstep with steady-state behaviour.
type NodePushService struct {
	nodes      *repo.NodeRepo
	accounts   *repo.AccountRepo
	users      *repo.UserRepo
	domains    *repo.DomainRepo
	subdomains *repo.SubdomainRepo
	emails     *repo.EmailAccountRepo
	forwarders *repo.EmailForwarderRepo
	cronJobs   *repo.CronJobRepo
	statics    *repo.StaticSiteRepo
	events     *EventDispatcher
	pusher     *ApplyChangePusher
	// inventory asks a node which domains it holds; nil asks nothing.
	inventory *ApplyChangePusher
	builders  *AgentPushHooks
	// accountLimit bounds the accounts one resync covers. A node past it
	// fails the resync rather than re-sending part of its accounts.
	accountLimit int
}

// nodePushAccountLimit is the default accountLimit.
const nodePushAccountLimit = 10_000

// accountResync holds the preflighted payload and resource identities for replay.
type accountResync struct {
	account  models.Account
	user     *models.User
	tenant   *agentv1.Tenant
	domains  []domainResync
	emails   []models.EmailAccount
	cronJobs []models.CronJob
}

type domainResync struct {
	domain     models.Domain
	subdomains []models.Subdomain
	forwarders []models.EmailForwarder
	// static is set when the domain's message names a static site.
	static bool
}

// ordinary reports a main or addon domain that serves no static site.
func (d *domainResync) ordinary() bool {
	return !d.static && d.domain.Type != models.DomainTypeParked
}

// NewNodePushService preflights tenant and domain payloads using the same
// readers and encryption keyring as live mutations. Event replay still reads
// fresh state under the resource locks before delivering dependent resources.
func NewNodePushService(db *sql.DB, keyring *crypto.Keyring, events *EventDispatcher) *NodePushService {
	builders := NewAgentPushHooks(nil, db, keyring, nil)
	builders.WithWhitelabelResolver(NewWhitelabelResolver(db))
	return &NodePushService{
		nodes:        repo.NewNodeRepo(db),
		accounts:     repo.NewAccountRepo(db),
		users:        repo.NewUserRepo(db),
		domains:      repo.NewDomainRepo(db),
		subdomains:   repo.NewSubdomainRepo(db),
		emails:       repo.NewEmailAccountRepo(db),
		forwarders:   repo.NewEmailForwarderRepo(db),
		cronJobs:     repo.NewCronJobRepo(db),
		statics:      repo.NewStaticSiteRepo(db),
		events:       events,
		builders:     builders,
		accountLimit: nodePushAccountLimit,
	}
}

// WithPusher attaches the direct pusher for the preflighted Tenant CREATE.
// Event replay follows only after the agent accepts the parent.
func (s *NodePushService) WithPusher(pusher *ApplyChangePusher) *NodePushService {
	s.pusher = pusher
	return s.WithInventory(pusher)
}

// WithInventory lets a replay ask the node which domains it holds, so that
// it also sends the removals the node missed.
func (s *NodePushService) WithInventory(pusher *ApplyChangePusher) *NodePushService {
	s.inventory = pusher
	return s
}

// PushNodeState walks every account on the node and re-emits the
// dispatcher events that turn into ApplyChange CREATE calls
// (Tenant, Domain, Subdomain, Email, Forwarder). The agent-side
// applyChange handlers are now idempotent on duplicate primary key
// — folding the re-emitted payload into existing state — so this
// path is safe to run any number of times. Database password is
// not panel-persisted and so is intentionally NOT re-emitted; an
// operator wanting to recover a lost-on-agent database must re-set
// the password through the panel.
//
// Preflight loads every account's resource lists, limits and full domains
// before sending anything. Event replay then revalidates current state and
// waits for each delivery. A failed delivery stops that account's later
// events, which may depend on it, but not the other accounts: one tenant's
// rejected change must not leave the rest of the node unrepaired. Every
// failure is returned; already applied changes are retained.
func (s *NodePushService) PushNodeState(ctx context.Context, nodeID uuid.UUID) error {
	if s.events == nil {
		return fmt.Errorf("node push: event dispatcher not wired")
	}
	node, err := s.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("load node %s: %w", nodeID, err)
	}
	if node == nil {
		return fmt.Errorf("node not found: %s", nodeID)
	}

	resyncs, err := s.loadNodeState(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("node push: read state of node %s: %w", node.Name, err)
	}

	var failures []error
	for i := range resyncs {
		if err := s.replayAccount(ctx, nodeID, &resyncs[i]); err != nil {
			failures = append(failures, err)
		}
	}

	slog.Info("re-emitted account events for node",
		"node", node.Name, "accounts", len(resyncs), "failed", len(failures))
	return errors.Join(failures...)
}

// PushAccountState re-sends one account's current state to its node, the
// replay PushNodeState runs for every account. It repairs changes that may
// not have reached the agent. A deleted or unplaced account has nothing to
// send.
func (s *NodePushService) PushAccountState(ctx context.Context, accountID uuid.UUID) error {
	if s.events == nil {
		return fmt.Errorf("account push: event dispatcher not wired")
	}
	acct, err := s.accounts.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("account push: load account %s: %w", accountID, err)
	}
	if acct == nil || acct.NodeID == nil || acct.Status == "deleted" {
		return nil
	}
	r, err := s.loadAccountState(ctx, *acct)
	if err != nil {
		return fmt.Errorf("account push: read state of account %s: %w", accountID, err)
	}
	return s.replayAccount(ctx, *acct.NodeID, &r)
}

// replayAccount sends one preflighted account, stopping at its first failed
// delivery because its later events build on the earlier ones. The removal
// of a domain the panel no longer has is the exception: the rest goes on
// without it where the node allows that, and the failure is returned at the
// end, so that the replay is repeated.
func (s *NodePushService) replayAccount(ctx context.Context, nodeID uuid.UUID, r *accountResync) error {
	if s.pusher != nil {
		// Other accounts may have been sent since the preflight. An older
		// choice would have the node remove versions the customer now keeps.
		revisions, err := s.builders.staticRevisions(ctx, r.account.ID)
		if err != nil {
			return fmt.Errorf("node push: %w", err)
		}
		r.tenant.StaticRevisions = revisions
		if err := s.pushTenantSync(ctx, nodeID, r.tenant); err != nil {
			return fmt.Errorf("node push: create tenant %s: %w", r.account.ID, err)
		}
	}
	var failures []error
	removed, err := s.missedRemovals(ctx, nodeID, r.account.ID)
	if err != nil {
		failures = append(failures, fmt.Errorf("node push: look for removed domains of account %s: %w", r.account.ID, err))
	}
	events := r.events(nodeID, removed)
	// Verification can owe mail DNS even without a mailbox. Finish it
	// after forwarder delivery, unless a mailbox already did so.
	for i := range r.domains {
		d := &r.domains[i].domain
		if repairOwesMailDNS(ctx, d.Name) {
			events = append(events, Event{Type: EventDomainOwnershipVerified, AccountID: r.account.ID, NodeID: &nodeID, Domain: d})
		}
	}
	for _, event := range events {
		event.Replay = true
		pushCtx, result := SynchronousAgentPushes(ctx)
		s.events.Emit(pushCtx, event)
		if err := result(); err != nil {
			failures = append(failures, fmt.Errorf("node push: %s for account %s: %w", event.Type, r.account.ID, err))
			if event.Type != EventDomainDeleted {
				break
			}
		}
	}
	return errors.Join(failures...)
}

// events lists what a replay sends. removed are the domains the node still
// has and the panel does not; with any, r.domains has the order of
// orderForStaticSites.
func (r *accountResync) events(nodeID uuid.UUID, removed []models.Domain) []Event {
	first, later := removalEvents(&r.account, nodeID, removed)
	var events []Event
	events = append(events, Event{
		Type:      EventAccountCreated,
		AccountID: r.account.ID,
		NodeID:    &nodeID,
		Account:   &r.account,
		User:      r.user,
	})
	events = append(events, first...)

	for j := range r.domains {
		d := &r.domains[j]
		if d.ordinary() {
			events, later = append(events, later...), nil
		}
		events = append(events, Event{
			Type:      EventDomainCreated,
			AccountID: r.account.ID,
			NodeID:    &nodeID,
			Domain:    &d.domain,
		})
		for k := range d.subdomains {
			events = append(events, Event{
				Type:      EventSubdomainCreated,
				AccountID: r.account.ID,
				NodeID:    &nodeID,
				Subdomain: &d.subdomains[k],
			})
		}
		for k := range d.forwarders {
			events = append(events, Event{
				Type:      EventEmailForwarderCreated,
				AccountID: r.account.ID,
				NodeID:    &nodeID,
				Forwarder: &d.forwarders[k],
			})
		}
	}
	events = append(events, later...)

	for j := range r.emails {
		events = append(events, Event{
			Type:      EventEmailCreated,
			AccountID: r.account.ID,
			NodeID:    &nodeID,
			Email:     &r.emails[j],
		})
	}

	for j := range r.cronJobs {
		events = append(events, Event{
			Type:      EventCronJobCreated,
			AccountID: r.account.ID,
			NodeID:    &nodeID,
			CronJob:   &r.cronJobs[j],
		})
	}
	return events
}

// loadNodeState reads what a resync sends for every account on the node.
func (s *NodePushService) loadNodeState(ctx context.Context, nodeID uuid.UUID) ([]accountResync, error) {
	accounts, total, err := s.accounts.ListByNode(ctx, nodeID, s.accountLimit, 0)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	if total > len(accounts) {
		return nil, fmt.Errorf("node has %d accounts, one resync covers at most %d", total, len(accounts))
	}
	out := make([]accountResync, 0, len(accounts))
	for i := range accounts {
		r, err := s.loadAccountState(ctx, accounts[i])
		if err != nil {
			return nil, fmt.Errorf("account %s: %w", accounts[i].ID, err)
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *NodePushService) loadAccountState(ctx context.Context, acct models.Account) (accountResync, error) {
	r := accountResync{account: acct}
	var err error
	if r.user, err = s.users.FindByID(ctx, acct.UserID); err != nil {
		return r, fmt.Errorf("look up user: %w", err)
	}
	if r.user == nil || r.user.Username == "" {
		return r, fmt.Errorf("user %s has no tenant username", acct.UserID)
	}
	domains, err := s.domains.ListByAccount(ctx, acct.ID)
	if err != nil {
		return r, fmt.Errorf("list domains: %w", err)
	}
	for _, d := range domains {
		// A dedicated site owns one vhost, including all its aliases.
		if acct.Kind == models.KindStatic && d.Type == models.DomainTypeParked {
			continue
		}
		dr := domainResync{domain: d}
		if dr.subdomains, err = s.subdomains.ListByDomain(ctx, d.ID); err != nil {
			return r, fmt.Errorf("list subdomains of %s: %w", d.Name, err)
		}
		// Email forwarders are scoped to the domain in the schema, not
		// the account.
		if dr.forwarders, err = s.forwarders.ListByDomain(ctx, d.ID); err != nil {
			return r, fmt.Errorf("list forwarders of %s: %w", d.Name, err)
		}
		r.domains = append(r.domains, dr)
	}
	if r.emails, err = s.emails.ListByAccount(ctx, acct.ID); err != nil {
		return r, fmt.Errorf("list email accounts: %w", err)
	}
	if r.cronJobs, err = s.cronJobs.ListByAccount(ctx, acct.ID); err != nil {
		return r, fmt.Errorf("list cron jobs: %w", err)
	}
	if r.tenant, err = s.tenantSyncPayload(ctx, &r.account, r.user, r.cronJobs); err != nil {
		return r, err
	}
	// Validate domains now, but let event replay rebuild and send them after
	// DNS seeding. Sending them in the initial tenant could start ACME before
	// the domain's records exist and stop recovery before seeding can run.
	for i := range r.domains {
		dom, err := s.builders.loadDomainProto(ctx, &r.domains[i].domain)
		if err != nil {
			return r, fmt.Errorf("load domain %s: %w", r.domains[i].domain.Name, err)
		}
		r.domains[i].static = dom.GetStaticSite() != nil
	}
	if err := s.orderForStaticSites(ctx, &r); err != nil {
		return r, err
	}
	return r, nil
}

// orderForStaticSites orders the domains of an account that has or had a
// static site so that each message is valid on the node, which refuses a
// domain naming a site that is not a static domain of the account in the
// state the message leaves, and the replay stops at the first refusal. The
// node may still hold an earlier state, so parked domains that no longer
// name a site go first, then the sites, then the parked domains that name
// them, then the other domains, whose parked domains no longer name them.
//
// Other accounts keep the type order (main, addon, parked): on a node that
// lacks the account, the PHP pool takes its directory from the first
// ordinary domain the node gets.
func (s *NodePushService) orderForStaticSites(ctx context.Context, r *accountResync) error {
	static := slices.ContainsFunc(r.domains, func(d domainResync) bool { return d.static })
	if !static {
		var err error
		if static, err = s.statics.AccountHasAny(ctx, r.account.ID); err != nil {
			return err
		}
	}
	if !static {
		return nil
	}
	rank := func(d domainResync) int {
		parked := d.domain.Type == models.DomainTypeParked
		switch {
		case parked && !d.static:
			return 0
		case d.static && !parked:
			return 1
		case parked:
			return 2
		default:
			return 3
		}
	}
	slices.SortStableFunc(r.domains, func(a, b domainResync) int { return rank(a) - rank(b) })
	return nil
}

// tenantSyncPayload shares plan/runtime construction with account creation.
func (s *NodePushService) tenantSyncPayload(ctx context.Context, acct *models.Account, user *models.User, jobs []models.CronJob) (*agentv1.Tenant, error) {
	username := ""
	if user != nil {
		username = user.Username
	}
	req, err := s.builders.TenantCreateRequest(ctx, acct.ID, acct, username, nil)
	if err != nil {
		return nil, err
	}
	tenant := req.GetTenant()
	for i := range jobs {
		tenant.CronJobs = append(tenant.CronJobs, cronJobProto(&jobs[i]))
	}
	return tenant, nil
}

// pushTenantSync sends a Tenant CREATE ApplyChange synchronously.
func (s *NodePushService) pushTenantSync(ctx context.Context, nodeID uuid.UUID, tenant *agentv1.Tenant) error {
	req := &agentv1.ChangeRequest{
		TenantId: tenant.Id,
		Type:     agentv1.ChangeType_CREATE,
		Change:   &agentv1.ChangeRequest_Tenant{Tenant: tenant},
	}
	syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := s.pusher.PushWithRetry(syncCtx, nodeID, req, DefaultRetryPolicy())
	if err != nil {
		return err
	}
	if result == nil {
		return fmt.Errorf("agent returned no tenant create result")
	}
	if !result.Success {
		return fmt.Errorf("agent rejected tenant create: %s", result.Message)
	}
	return nil
}

// TriggerPushForAccount looks up the account's node and pushes if configured.
// Safe to call in a goroutine — logs errors instead of returning them.
func (s *NodePushService) TriggerPushForAccount(ctx context.Context, accountID uuid.UUID) {
	acct, err := s.accounts.FindByID(ctx, accountID)
	if err != nil || acct == nil || acct.NodeID == nil {
		return
	}

	if err := s.PushNodeState(ctx, *acct.NodeID); err != nil {
		slog.Error("push to agent failed", "node_id", acct.NodeID, "error", err)
	}
}
