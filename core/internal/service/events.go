package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// EventType identifies the kind of event.
type EventType string

const (
	EventDomainCreated EventType = "domain.created"
	EventDomainDeleted EventType = "domain.deleted"
	// EventDomainDnsChanged fires when a domain's zone records are
	// mutated — user-driven via the DNS record handlers, bulk via
	// ImportDNSZone, or side-effect via DNSHooks adding/removing
	// subdomain A records on the parent zone. Event.Domain carries
	// at least the domain id; subscribers re-read the current record
	// set from the DB so they always push the authoritative state.
	EventDomainDnsChanged EventType = "domain.dns_changed"
	// EventFleetNameserversSet fires after a fleet nameserver list is
	// saved and when a nameserver apply job starts. It carries no account
	// or domain; DNSHooks gives every domain that still has no zone the
	// zone it would have got when it was created.
	EventFleetNameserversSet EventType = "dns.fleet_nameservers_set"
	// EventDomainSSLChanged fires when a domain's ssl_enabled flag is
	// flipped after creation. Carries the post-update Domain so the
	// agent push hook can ApplyChange(UPDATE Domain) and the agent's
	// nginx provisioner re-renders the vhost. Distinct from
	// EventDomainDnsChanged so handlers that care about TLS state
	// don't have to disambiguate from DNS-only mutations.
	EventDomainSSLChanged EventType = "domain.ssl_changed"
	// EventDomainMailPolicyChanged fires when a domain's MTA-STS mode
	// is changed. Carries the post-update Domain. AgentPushHooks pushes
	// the domain (so the agent re-renders the policy host + manifest)
	// and DNSHooks re-runs the mail-DNS auto-config so the _mta-sts TXT
	// id and host records are republished or retracted to match.
	EventDomainMailPolicyChanged EventType = "domain.mail_policy_changed"
	EventDomainUpdated           EventType = "domain.updated"
	// EventDomainOwnershipVerified fires once when an account proves it
	// owns a domain. Event.Domain carries the domain id; AgentPushHooks
	// pushes the domain with its mail turned on and replays its forwarders.
	EventDomainOwnershipVerified EventType = "domain.ownership_verified"
	// EventDomainOwnershipWithdrawn fires when the panel clears a legacy
	// verification. Event.Domain carries the domain id; AgentPushHooks
	// reloads the domain and pushes it with its mail turned off.
	EventDomainOwnershipWithdrawn EventType = "domain.ownership_withdrawn"
	EventSubdomainCreated         EventType = "subdomain.created"
	EventSubdomainDeleted         EventType = "subdomain.deleted"
	EventEmailCreated             EventType = "email.created"
	EventEmailUpdated             EventType = "email.updated"
	EventEmailDeleted             EventType = "email.deleted"
	EventEmailForwarderCreated    EventType = "email_forwarder.created"
	// EventEmailForwarderUpdated fires when a forwarder's source or
	// destination changes. Event.Forwarder carries the new pair and
	// Event.PreviousForwarder the pair it replaced.
	EventEmailForwarderUpdated EventType = "email_forwarder.updated"
	EventEmailForwarderDeleted EventType = "email_forwarder.deleted"
	// EventDatabaseCreated/Updated/Deleted fire when a tenant database
	// is provisioned, credential-rotated, or removed. Event.Database
	// carries the panel-side row; the transient password (needed by
	// the agent to create or rotate the DB user on MySQL/PostgreSQL)
	// is attached as Event.DatabasePassword — deliberately NOT a
	// field on models.Database, because the panel does not persist
	// credentials. Only the agent-side store holds them long-term.
	EventDatabaseCreated     EventType = "database.created"
	EventDatabaseUpdated     EventType = "database.updated"
	EventDatabaseDeleted     EventType = "database.deleted"
	EventDatabaseUserCreated EventType = "database_user.created"
	EventDatabaseUserUpdated EventType = "database_user.updated"
	EventDatabaseUserDeleted EventType = "database_user.deleted"
	EventCronJobCreated      EventType = "cron_job.created"
	EventCronJobUpdated      EventType = "cron_job.updated"
	EventCronJobDeleted      EventType = "cron_job.deleted"
	EventBackupCompleted     EventType = "backup.completed"
	EventBackupFailed        EventType = "backup.failed"
	EventBackupRestored      EventType = "backup.restored"
	EventSecurityFinding     EventType = "security.finding_received"
	// EventStaticSiteDeployed and EventStaticSiteDeployFailed report the
	// end of a static site deploy whose finish was accepted. They are for
	// webhooks: the node did its part before, or was never reached.
	EventStaticSiteDeployed     EventType = "static_site.deployed"
	EventStaticSiteDeployFailed EventType = "static_site.deploy_failed"
	EventAccountCreated         EventType = "account.created"
	// EventAccountUpdated fires when an account's underlying plan or
	// status is mutated outside of the dedicated Suspend / Activate
	// service methods. Event.Account carries the post-update state.
	// Subscribers read .PlanID / .Status to decide whether the change
	// needs to reach the agent.
	EventAccountUpdated EventType = "account.updated"
	// EventAccountNodeChanged fires after an account's node pointer
	// moved: an admin assigned or reassigned the node, or a migration
	// completed successfully. Temporary migration placements and rollbacks
	// do not fire it. NodeID is the new node and
	// PreviousNodeID the old one, nil when the account was unplaced.
	// Account edits that keep the node never fire it, so DNS that
	// follows the node is left alone by runtime, php.ini, plan or
	// spam-policy changes.
	EventAccountNodeChanged EventType = "account.node_changed"
	// EventAccountAddressChanged fires after the dedicated addresses an
	// account holds changed while its node did not: a plan change, or a
	// migration rolled back onto other addresses. NodeID and
	// PreviousNodeID are both the account's node. The agent receives the
	// addresses with the account update; DNS follows them.
	EventAccountAddressChanged EventType = "account.address_changed"
	// EventTenantStatusChanged fires when an account transitions
	// between active and suspended. Event.Account carries the new
	// state (reads .Status). Distinct from EventAccountCreated so
	// subscribers that only care about transitions do not also get
	// woken on initial placement.
	EventTenantStatusChanged EventType = "tenant.status_changed"
	// EventTenantDeleted fires when an account is terminated:
	// admin-driven (operator clicks Terminate in the SPA) or
	// future automated paths. The agent-push hook turns this into
	// an ApplyChange(DELETE Tenant) so the agent runs Deprovision
	// across every provisioner. Distinct from
	// EventTenantStatusChanged because the wire shape differs
	// (DELETE vs UPDATE) and so subscribers that only care about
	// the soft-delete transition don't have to disambiguate from
	// every other status flip.
	EventTenantDeleted EventType = "tenant.deleted"
)

// Event carries context about something that just happened.
type Event struct {
	Type      EventType
	AccountID uuid.UUID
	NodeID    *uuid.UUID
	// Node and address changes carry the placement before the transaction.
	PreviousNodeID *uuid.UUID
	PreviousIPs    []string

	Domain    *models.Domain
	Subdomain *models.Subdomain
	Email     *models.EmailAccount
	Forwarder *models.EmailForwarder
	// PreviousForwarder is set only on EventEmailForwarderUpdated.
	PreviousForwarder *models.EmailForwarder
	Database          *models.Database
	DatabaseUser      *models.DatabaseUser
	CronJob           *models.CronJob
	Account           *models.Account
	User              *models.User
	// StaticDeploy is set only on the static site deploy events.
	StaticDeploy *models.StaticDeploy

	// DatabasePassword is the transient credential the panel hands the
	// agent on database CREATE/UPDATE. Panel does NOT persist it; only
	// subscribers that need to forward the credential (the agent push
	// hook) read this field, then it is discarded with the event. For
	// non-database events the field is empty.
	DatabasePassword     string
	DatabaseUserPassword string

	// Replay marks an event a resync re-sends from current panel state.
	// Nothing changed, so customer webhooks ignore it.
	Replay bool
}

// EventHandler processes an event. Errors are logged, not propagated.
type EventHandler func(ctx context.Context, e Event)

// EventDispatcher manages subscriptions and dispatching.
type EventDispatcher struct {
	handlers      map[EventType][]EventHandler
	resourceTurns *resourceGate
}

func NewEventDispatcher() *EventDispatcher {
	return &EventDispatcher{
		handlers:      make(map[EventType][]EventHandler),
		resourceTurns: newResourceGate(),
	}
}

// sharingTurns returns a dispatcher with no subscribers whose resource
// deliveries take turns with d's, for replaying events to a subset of d's
// subscribers without reordering them against live changes.
func (d *EventDispatcher) sharingTurns() *EventDispatcher {
	return &EventDispatcher{
		handlers:      make(map[EventType][]EventHandler),
		resourceTurns: d.resourceTurns,
	}
}

// On registers a handler for an event type.
func (d *EventDispatcher) On(eventType EventType, handler EventHandler) {
	d.handlers[eventType] = append(d.handlers[eventType], handler)
}

// Emit fires all handlers for the event type synchronously.
// Handlers that panic are recovered; errors are logged.
func (d *EventDispatcher) Emit(ctx context.Context, e Event) {
	for _, h := range d.handlers[e.Type] {
		func() {
			defer func() {
				if r := recover(); r != nil {
					recordPushError(ctx, fmt.Errorf("event %s handler panicked: %v", e.Type, r))
					slog.Error("event handler panicked", "event", e.Type, "panic", r)
				}
			}()
			h(ctx, e)
		}()
	}
}
