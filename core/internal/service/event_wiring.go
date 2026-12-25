package service

import (
	"database/sql"
	"log/slog"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// EventWiring is the panel's standard event plumbing: DNS hooks, agent push
// hooks, the shared mail-DNS auto-config, and the webhook dispatcher, all
// registered on one dispatcher.
//
// It exists so every part of the panel that creates the same rows provisions
// them the same way. A background worker wired with a subset of these hooks
// creates accounts the fleet never hears about, and the gap only shows up as a
// tenant that exists in the database and nowhere else.
type EventWiring struct {
	Events  *EventDispatcher
	Pusher  *ApplyChangePusher
	Push    *AgentPushHooks
	DNS     *DNSHooks
	MailDNS *MailDNSAutoConfig
	// CAA owns the panel's CAA records; main runs its publication worker.
	CAA *CAAService
	// Repair re-sends an account's current state; failed background
	// pushes and the orphan scan schedule it.
	Repair *AccountRepairer
	// Resync re-sends a whole node's current state, as Push Config does,
	// through the same agent-only replay as Repair; a node whose agent
	// comes back schedules it.
	Resync *NodeResyncer
	Replay *NodePushService
}

// WireEvents builds and registers the standard hook set on a fresh dispatcher.
func WireEvents(db *sql.DB, pusher *ApplyChangePusher, keyring *crypto.Keyring, publicURL string, logger *slog.Logger) *EventWiring {
	events := NewEventDispatcher()

	dnsHooks := RegisterDNSHooks(events,
		repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db),
		repo.NewDomainRepo(db),
		repo.NewNodeRepo(db), repo.NewAccountRepo(db),
		NewZoneCreator(db),
	)
	pushHooks := NewAgentPushHooks(pusher, db, keyring, logger)
	// Effective whitelabel branding travels with each tenant push so the
	// agent can render a branded "account suspended" placeholder page.
	pushHooks.WithWhitelabelResolver(NewWhitelabelResolver(db))
	// MailDNSAutoConfig fires after a tenant's first email account per domain
	// to populate MX/SPF/DKIM/DMARC. Built after the push hooks so the email
	// push completes before auto-config polls the agent for the DKIM record.
	mailDNS := NewMailDNSAutoConfig(
		pusher,
		repo.NewDomainRepo(db),
		repo.NewAccountRepo(db),
		repo.NewDnsZoneRepo(db),
		repo.NewDnsRecordRepo(db),
		repo.NewNodeRepo(db),
		events,
		logger,
		publicURL,
	)
	pushHooks.WithMailDNS(mailDNS)
	// Route database events to Patroni HA cluster members when the account is
	// placed on a cluster; node-local otherwise.
	pushHooks.WithDBClusters(repo.NewDbClusterRepo(db))
	// The same auto-config drives onDomainCreated so a fresh domain has
	// MX/SPF/DMARC + mail.<domain> A records published at create time, not
	// only after the first email account. The DNS-hooks side uses the
	// no-DKIM-wait variant; the push-hooks side keeps the wait, because the
	// email push and DKIM key generation race.
	dnsHooks.WithMailDNS(mailDNS)
	caa := NewCAAService(db, events)
	dnsHooks.WithCAA(caa)
	RegisterAgentPushHooks(events, pushHooks)
	// A repair replays only the agent pushes. The panel-side subscribers
	// (DNS seeding, customer webhooks) ran when the change was made; an
	// automatic replay must neither notify customers again nor recreate
	// DNS records a tenant has since removed.
	repairEvents := agentRepairEvents(events, pushHooks)
	// The guarded account event creates the tenant. A direct preflight push
	// would bypass both the delivery gate and the current-state checks.
	replay := NewNodePushService(db, keyring, repairEvents).WithInventory(pusher)
	repair := NewAccountRepairer(replay.PushAccountState, logger)
	pushHooks.WithRepair(repair)
	RegisterWebhookDispatcher(events, NewWebhookDispatcher(
		repo.NewWebhookEndpointRepo(db, keyring),
		repo.NewWebhookDeliveryRepo(db),
		NewFleetAddresses(repo.NewNodeRepo(db), logger).Deny,
		logger,
	))

	return &EventWiring{Events: events, Pusher: pusher, Push: pushHooks, DNS: dnsHooks, MailDNS: mailDNS, CAA: caa, Repair: repair,
		Replay: replay, Resync: NewNodeResyncer(replay.PushNodeState, logger)}
}

func agentRepairEvents(events *EventDispatcher, live *AgentPushHooks) *EventDispatcher {
	replay := events.sharingTurns()
	hooks := *live
	// Email creation calls mail DNS directly, outside the DNS subscribers.
	// Replay limits it to the domains the repair owes.
	hooks.repairReplay = true
	hooks.repair = nil
	if live.mailDNS != nil {
		mailDNS := *live.mailDNS
		mailDNS.events = replay
		hooks.mailDNS = &mailDNS
	}
	hooks.resourceTurns = replay.resourceTurns
	// Mail DNS emits this inside the mailbox's delivery turn, so it must
	// neither re-enter the gate nor reach live panel subscribers.
	replay.On(EventDomainDnsChanged, hooks.onDomainDnsChanged)
	for _, subscriber := range []struct {
		typ    EventType
		handle EventHandler
	}{
		{EventAccountCreated, hooks.onAccountCreated},
		{EventDomainCreated, hooks.trackDomain(hooks.onDomainCreated)},
		{EventDomainOwnershipVerified, hooks.trackDomain(hooks.onDomainOwnershipVerified)},
		{EventDomainDeleted, hooks.trackDomain(hooks.onDomainDeleted)},
		{EventSubdomainCreated, hooks.onSubdomainCreated},
		{EventEmailForwarderCreated, hooks.onForwarderCreated},
		{EventEmailCreated, hooks.onEmailCreated},
		{EventCronJobCreated, hooks.onCronJobCreated},
	} {
		replay.On(subscriber.typ, hooks.resourceHandler(subscriber.handle))
	}
	return replay
}
