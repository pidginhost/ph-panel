package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type afterResourceLockKey struct{}

// afterResourceLock collects work a guarded delivery defers until its
// account transaction has ended.
type afterResourceLock struct {
	fns      []func()
	released bool
}

// runAfterResourceLock runs fn once the delivery's account transaction has
// ended, still inside the account's delivery turn. Work that locks the
// account row in its own transaction, such as mail DNS auto-configuration,
// would otherwise wait on the lock the delivery holds until its timeout.
// Outside a guarded delivery fn runs at once.
func runAfterResourceLock(ctx context.Context, fn func()) {
	if queue, ok := ctx.Value(afterResourceLockKey{}).(*afterResourceLock); ok && !queue.released {
		queue.fns = append(queue.fns, fn)
		return
	}
	fn()
}

// Detached workers run after EventDispatcher.Emit's recovery scope ends.
func recoverResourceEvent(ctx context.Context, e Event) {
	if p := recover(); p != nil {
		err := fmt.Errorf("resource event %s handler panicked: %v", e.Type, p)
		recordPushError(ctx, err)
		slog.ErrorContext(ctx, "resource event panicked", "event", e.Type, "account_id", e.AccountID, "error", err)
	}
}

// guardResourceEvent prevents delayed operations from overriding current
// state. The account lock spans validation and delivery, so name reuse and
// status writes cannot race with an old DELETE or activation in flight.
func guardResourceEvent(ctx context.Context, accounts *repo.AccountRepo, e Event, handle EventHandler) {
	defer recoverResourceEvent(ctx, e)
	queue := &afterResourceLock{}
	ctx = context.WithValue(ctx, afterResourceLockKey{}, queue)
	err := accounts.WithResourceLock(ctx, e.AccountID, func(db repo.DBTX) error {
		current, err := currentResourceEvent(ctx, db, e)
		if err != nil {
			return err
		}
		if current != nil {
			handle(ctx, *current)
		}
		return nil
	})
	if err != nil {
		recordPushError(ctx, err)
		slog.WarnContext(ctx, "resource event failed", "event", e.Type, "account_id", e.AccountID, "error", err)
	}
	// A callback can emit DNS work with the same context. Its follow-up
	// must run now, since the transaction has already ended.
	queue.released = true
	for _, fn := range queue.fns {
		fn()
	}
}

// currentResourceEvent reloads the event's row and returns nil when the
// event no longer applies to it. A delete may name a child of a removed
// domain, since domain removal deletes its mailboxes and subdomains; the
// replacement check then matches by name, because a recreated resource
// lives under the re-added domain's new row.
func currentResourceEvent(ctx context.Context, db repo.DBTX, e Event) (*Event, error) {
	if e.NodeID != nil {
		account, err := repo.NewAccountRepo(db).FindByID(ctx, e.AccountID)
		if err != nil {
			return nil, fmt.Errorf("load resource event placement: %w", err)
		}
		if account == nil || account.NodeID == nil || *account.NodeID != *e.NodeID {
			return nil, nil
		}
	}
	var domainID uuid.UUID
	switch e.Type {
	case EventDatabaseCreated, EventDatabaseUpdated:
		// The password travels only on the event.
		if e.Database == nil {
			return nil, nil
		}
		database, err := repo.NewDatabaseRepo(db).FindByID(ctx, e.Database.ID)
		if err != nil {
			return nil, fmt.Errorf("load event database: %w", err)
		}
		if database == nil || database.AccountID != e.AccountID {
			return nil, nil
		}
		e.Database = database
		return &e, nil
	case EventDatabaseUserCreated, EventDatabaseUserUpdated:
		if e.DatabaseUser == nil {
			return nil, nil
		}
		user, err := repo.NewDatabaseUserRepo(db).FindByID(ctx, e.DatabaseUser.ID)
		if err != nil {
			return nil, fmt.Errorf("load event database user: %w", err)
		}
		if user == nil || user.AccountID != e.AccountID {
			return nil, nil
		}
		e.DatabaseUser = user
		return &e, nil
	case EventDatabaseUserDeleted:
		// Hard-deleted like a database, so the same name may be in use again.
		if e.DatabaseUser == nil || e.DatabaseUser.AccountID != e.AccountID {
			return nil, nil
		}
		var replaced bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM database_users WHERE account_id=$1 AND engine=$2 AND username=$3)`,
			e.AccountID, e.DatabaseUser.Engine, e.DatabaseUser.Username).Scan(&replaced); err != nil {
			return nil, fmt.Errorf("check replacement database user: %w", err)
		}
		if replaced {
			return nil, nil
		}
		return &e, nil
	case EventDatabaseDeleted:
		// Database rows are hard-deleted before delivery. A delayed cascade
		// must not drop a new database that has since claimed the same name.
		if e.Database == nil || e.Database.AccountID != e.AccountID {
			return nil, nil
		}
		var replaced bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM databases WHERE account_id=$1 AND lower(name)=lower($2))`,
			e.AccountID, e.Database.Name).Scan(&replaced); err != nil {
			return nil, fmt.Errorf("check replacement database: %w", err)
		}
		if replaced {
			return nil, nil
		}
		return &e, nil
	case EventAccountCreated, EventAccountUpdated:
		if e.Type == EventAccountUpdated && e.Account == nil {
			return nil, nil
		}
		// An edit can commit before a job claims and suspends the account,
		// then arrive last. Hold the lock through delivery of the current row.
		account, err := repo.NewAccountRepo(db).FindByID(ctx, e.AccountID)
		if err != nil {
			return nil, fmt.Errorf("load event account: %w", err)
		}
		if account == nil || account.Status == models.StatusDeleted || account.NodeID == nil {
			return nil, nil
		}
		user, err := repo.NewUserRepo(db).FindByID(ctx, account.UserID)
		if err != nil {
			return nil, fmt.Errorf("load event user: %w", err)
		}
		e.Account, e.User = account, user
		if e.Type == EventAccountCreated && e.Domain != nil {
			d, err := repo.NewDomainRepo(db).FindForDelivery(ctx, e.Domain.ID)
			if err != nil {
				return nil, fmt.Errorf("read initial domain: %w", err)
			}
			e.Domain = nil
			if d != nil && d.AccountID == account.ID && d.Status != models.DomainStatusDeleted && d.Type != models.DomainTypeParked {
				e.Domain = d
			}
		}
		return &e, nil
	case EventDomainCreated, EventDomainUpdated, EventDomainSSLChanged, EventDomainMailPolicyChanged, EventDomainOwnershipVerified, EventDomainOwnershipWithdrawn:
		if e.Domain == nil {
			return nil, nil
		}
		domain, err := repo.NewDomainRepo(db).FindForDelivery(ctx, e.Domain.ID)
		if err != nil {
			return nil, fmt.Errorf("load replay domain: %w", err)
		}
		if domain == nil || domain.AccountID != e.AccountID || domain.Status == models.DomainStatusDeleted {
			return nil, nil
		}
		if e.Type == EventDomainOwnershipVerified && domain.OwnershipVerifiedAt == nil {
			return nil, nil
		}
		e.Domain = domain
		return &e, nil
	case EventCronJobCreated, EventCronJobUpdated:
		if e.CronJob == nil {
			return nil, nil
		}
		job, err := repo.NewCronJobRepo(db).FindByIDForUpdate(ctx, e.CronJob.ID)
		if err != nil {
			return nil, fmt.Errorf("load replay cron job: %w", err)
		}
		if job == nil || job.AccountID != e.AccountID {
			return nil, nil
		}
		e.CronJob = job
		return &e, nil
	case EventCronJobDeleted:
		// The row is gone and its ID is never used again.
		if e.CronJob == nil || e.CronJob.AccountID != e.AccountID {
			return nil, nil
		}
		return &e, nil
	case EventTenantStatusChanged:
		if e.Account == nil {
			return nil, nil
		}
		account, err := repo.NewAccountRepo(db).FindByID(ctx, e.AccountID)
		if err != nil {
			return nil, fmt.Errorf("load status event account: %w", err)
		}
		if account == nil || account.Status != e.Account.Status {
			return nil, nil
		}
		user, err := repo.NewUserRepo(db).FindByID(ctx, account.UserID)
		if err != nil {
			return nil, fmt.Errorf("load status event user: %w", err)
		}
		if user == nil {
			return nil, fmt.Errorf("status event account %s has no user", e.AccountID)
		}
		e.Account, e.User = account, user
		return &e, nil
	case EventDomainDeleted:
		if e.Domain == nil {
			return nil, nil
		}
		domain, err := repo.NewDomainRepo(db).FindByID(ctx, e.Domain.ID)
		if err != nil {
			return nil, fmt.Errorf("load removed domain: %w", err)
		}
		if domain == nil || domain.AccountID != e.AccountID || domain.Status != models.DomainStatusDeleted {
			return nil, nil
		}
		replaced, err := liveWebNameExists(ctx, db, domain.Name, e.AccountID)
		if err != nil {
			return nil, fmt.Errorf("check replacement domain: %w", err)
		}
		if replaced {
			return nil, nil
		}
		e.Domain = domain
		return &e, nil
	case EventEmailForwarderCreated:
		if e.Forwarder == nil {
			return nil, nil
		}
		forwarder, err := repo.NewEmailForwarderRepo(db).FindByID(ctx, e.Forwarder.ID)
		if err != nil {
			return nil, fmt.Errorf("load event forwarder: %w", err)
		}
		if forwarder == nil || forwarder.AccountID != e.AccountID {
			return nil, nil
		}
		e.Forwarder = forwarder
		domainID = forwarder.DomainID
	case EventEmailForwarderUpdated:
		// The row holds the newest pair. The replaced pair is removed
		// unless a forwarder routes it again, even when the row itself
		// is gone: its deletion event names only the pair it last had.
		if e.Forwarder == nil || e.PreviousForwarder == nil || e.PreviousForwarder.AccountID != e.AccountID {
			return nil, nil
		}
		forwarder, err := repo.NewEmailForwarderRepo(db).FindByID(ctx, e.Forwarder.ID)
		if err != nil {
			return nil, fmt.Errorf("load updated forwarder: %w", err)
		}
		var previousRouted bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM email_forwarders WHERE account_id=$1
			AND lower(source)=lower($2) AND destination=$3)`,
			e.AccountID, e.PreviousForwarder.Source, e.PreviousForwarder.Destination).Scan(&previousRouted); err != nil {
			return nil, fmt.Errorf("check replaced forwarder pair: %w", err)
		}
		if forwarder == nil || forwarder.AccountID != e.AccountID {
			e.Forwarder = nil
		} else {
			e.Forwarder = forwarder
		}
		if previousRouted {
			e.PreviousForwarder = nil
		}
		if e.Forwarder == nil && e.PreviousForwarder == nil {
			return nil, nil
		}
		if e.Forwarder != nil {
			domainID = e.Forwarder.DomainID
		} else {
			domainID = e.PreviousForwarder.DomainID
		}
	case EventEmailForwarderDeleted:
		// Forwarders are hard-deleted; their committed event retains the
		// identity. A replacement may be under a newly added parent row.
		if e.Forwarder == nil || e.Forwarder.AccountID != e.AccountID {
			return nil, nil
		}
		var replaced bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM email_forwarders WHERE account_id=$1
			AND lower(source)=lower($2) AND destination=$3)`,
			e.AccountID, e.Forwarder.Source, e.Forwarder.Destination).Scan(&replaced); err != nil {
			return nil, fmt.Errorf("check replacement forwarder: %w", err)
		}
		if replaced {
			return nil, nil
		}
		domainID = e.Forwarder.DomainID
	case EventEmailCreated, EventEmailUpdated, EventEmailDeleted:
		if e.Email == nil {
			return nil, nil
		}
		email, err := repo.NewEmailAccountRepo(db).FindByID(ctx, e.Email.ID)
		if err != nil {
			return nil, fmt.Errorf("load event mailbox: %w", err)
		}
		if email == nil || email.AccountID != e.AccountID {
			return nil, nil
		}
		if e.Type == EventEmailDeleted {
			if email.Status != models.EmailStatusDeleted {
				return nil, nil
			}
			var replaced bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM email_accounts e
				JOIN domains d ON d.id = e.domain_id
				JOIN domains old ON old.id = $1
				WHERE e.account_id=$3 AND lower(d.name)=lower(old.name) AND d.status!='deleted'
				AND lower(e.local_part)=lower($2) AND e.status!='deleted')`,
				email.DomainID, email.LocalPart, e.AccountID).Scan(&replaced); err != nil {
				return nil, fmt.Errorf("check replacement mailbox: %w", err)
			}
			if replaced {
				return nil, nil
			}
		} else if email.Status == models.EmailStatusDeleted {
			return nil, nil
		}
		e.Email = email
		domainID = email.DomainID
	case EventSubdomainCreated, EventSubdomainDeleted:
		if e.Subdomain == nil {
			return nil, nil
		}
		sub, err := repo.NewSubdomainRepo(db).FindByID(ctx, e.Subdomain.ID)
		if err != nil {
			return nil, fmt.Errorf("load event subdomain: %w", err)
		}
		if sub == nil || sub.AccountID != e.AccountID {
			return nil, nil
		}
		if e.Type == EventSubdomainDeleted {
			if sub.Status != models.DomainStatusDeleted {
				return nil, nil
			}
			parent, err := repo.NewDomainRepo(db).FindByID(ctx, sub.DomainID)
			if err != nil {
				return nil, fmt.Errorf("load removed subdomain parent: %w", err)
			}
			if parent == nil {
				return nil, nil
			}
			// The same full hostname can be recreated with a different
			// parent and prefix (www.blog + example.com -> www + blog.example.com).
			replaced, err := liveWebNameExists(ctx, db, sub.Prefix+"."+strings.TrimSpace(parent.Name), uuid.Nil)
			if err != nil {
				return nil, fmt.Errorf("check replacement subdomain: %w", err)
			}
			if replaced {
				return nil, nil
			}
		} else if sub.Status == models.DomainStatusDeleted {
			return nil, nil
		}
		e.Subdomain = sub
		domainID = sub.DomainID
	default:
		return nil, fmt.Errorf("unsupported resource event %s", e.Type)
	}
	// Removal may name a child of a removed domain; so may an update whose
	// row has gone, since it then only removes the replaced pair.
	deleted := e.Type == EventEmailDeleted || e.Type == EventSubdomainDeleted || e.Type == EventEmailForwarderDeleted ||
		(e.Type == EventEmailForwarderUpdated && e.Forwarder == nil)
	var owned bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM domains WHERE id=$1 AND account_id=$2 AND ($3 OR status!='deleted'))`,
		domainID, e.AccountID, deleted).Scan(&owned); err != nil {
		return nil, fmt.Errorf("check resource parent: %w", err)
	}
	if !owned {
		return nil, nil
	}
	return &e, nil
}

// Domains and subdomains share the node's web-server hostname namespace.
// Only a domain DELETE may retire a standalone vhost whose name is now
// an alias on another site of the same dedicated account.
func liveWebNameExists(ctx context.Context, db repo.DBTX, name string, deletingAccount uuid.UUID) (bool, error) {
	domains, err := repo.NewDomainRepo(db).FindActiveByNames(ctx, []string{name})
	if err != nil {
		return false, err
	}
	for _, d := range domains {
		if d.AccountID != deletingAccount || d.Type != models.DomainTypeParked {
			return true, nil
		}
		account, err := repo.NewAccountRepo(db).FindByID(ctx, deletingAccount)
		if err != nil {
			return false, err
		}
		if account == nil || account.Kind != models.KindStatic {
			return true, nil
		}
	}
	return repo.NewSubdomainRepo(db).ActiveFQDNExists(ctx, name)
}

// A site push replaces the entire vhost, including its aliases and release.
// Reload under the same account lock taken by changes to site names so a
// delayed worker cannot restore an old alias or a placeholder.
func (h *AgentPushHooks) orderedSiteHandler(handle EventHandler) EventHandler {
	guarded, ordered := h.resourceHandler(h.trackDomain(handle)), h.domainHandler(handle)
	return func(ctx context.Context, e Event) {
		// A hosting account may use the same release folder, but its
		// optional site can be disabled while a first publish is in flight.
		// Keep the existing rollback protocol for that case.
		account := e.Account
		if account == nil && e.Domain != nil && e.Domain.DocumentRoot == models.StaticDocumentRoot(e.Domain.Name) {
			var err error
			account, err = h.accounts.FindByID(ctx, e.AccountID)
			if err != nil {
				recordPushError(ctx, err)
				h.logger.WarnContext(ctx, "read site account before dispatch", "account_id", e.AccountID, "error", err)
				return
			}
		}
		// ProvisionAccount pins the creation to its original node. Reload
		// both the tenant and its initial domain before sending that CREATE.
		if (account != nil && account.Kind == models.KindStatic) || (e.Type == EventAccountCreated && e.NodeID != nil) {
			guarded(ctx, e)
			return
		}
		if e.Type == EventAccountCreated {
			handle(ctx, e)
			return
		}
		ordered(ctx, e)
	}
}

// heldTurnKey carries the account whose delivery turn a context runs in.
type heldTurnKey struct{}

// domainHandler delivers a domain push from the row as it is then. Unlike
// resourceHandler it waits for no other push: one that hangs would hold up
// every site and zone of its account. It takes no account lock either, which
// DNS maintenance waits for while it holds the DNS fleet lock.
func (h *AgentPushHooks) domainHandler(handle EventHandler) EventHandler {
	send := h.trackDomain(func(ctx context.Context, e Event) {
		defer recoverResourceEvent(ctx, e)
		domain, err := h.domains.FindByID(ctx, e.Domain.ID)
		if err != nil {
			recordPushError(ctx, fmt.Errorf("load event domain: %w", err))
			h.logger.WarnContext(ctx, "domain event not delivered", "event", e.Type, "account_id", e.AccountID, "error", err)
			return
		}
		if domain == nil || domain.AccountID != e.AccountID || domain.Status == models.DomainStatusDeleted {
			// A waiting publisher needs proof that the node applied the zone.
			if e.Type == EventDomainDnsChanged {
				recordPushError(ctx, fmt.Errorf("DNS domain %s is no longer live on account %s", e.Domain.ID, e.AccountID))
			}
			return
		}
		e.Domain = domain
		handle(ctx, e)
	})
	deliver := h.queued(func(ctx context.Context, e Event, timeout time.Duration) {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		send(ctx, e)
	})
	return func(ctx context.Context, e Event) {
		if e.Domain != nil {
			deliver(ctx, e)
		}
	}
}

// trackDomain notes the pushes of one domain name that are under way together,
// also when it was removed and added again. The node may apply those in any
// order, so the last to finish in this process sends the stored state once
// more. The handler must read that state after tracking starts or hold a
// lock that keeps it from changing.
func (h *AgentPushHooks) trackDomain(handle EventHandler) EventHandler {
	return func(ctx context.Context, e Event) {
		if e.Domain == nil {
			handle(ctx, e)
			return
		}
		name := e.Domain.Name
		if name == "" {
			// Some publishers only have an ID. Resolve the name first,
			// then let the handler reload the state under tracking.
			d, err := h.domains.FindByID(ctx, e.Domain.ID)
			if err != nil {
				recordPushError(ctx, fmt.Errorf("resolve domain push name: %w", err))
				return
			}
			if d == nil {
				if e.Type == EventDomainDnsChanged {
					recordPushError(ctx, fmt.Errorf("DNS domain %s is no longer live on account %s", e.Domain.ID, e.AccountID))
				}
				return
			}
			name = d.Name
		}
		name = domainname.LookupNames([]string{name})[0]
		if events := h.resourceTurns.pushDomain(name, []Event{e}, func() { handle(ctx, e) }); events != nil {
			runAfterResourceLock(ctx, func() {
				// A fresh edit can overtake a correction too. Keep only
				// one frame even when edits arrive continuously.
				for events != nil {
					events = h.resourceTurns.pushDomain(name, events, func() {
						for _, overlapping := range events {
							h.resendDomain(ctx, overlapping)
						}
					})
				}
			})
		}
	}
}

// resendDomain leaves the node with the stored state of e's domain, or of the
// one that has its name now. The push before it may have used up its time.
func (h *AgentPushHooks) resendDomain(ctx context.Context, e Event) {
	defer recoverResourceEvent(ctx, e)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.pushTimeout)
	defer cancel()
	domain, err := h.domains.FindByID(ctx, e.Domain.ID)
	if err != nil || domain == nil {
		if err != nil {
			recordPushError(ctx, fmt.Errorf("load domain to send again: %w", err))
		}
		return
	}
	if domain.AccountID != e.AccountID {
		return
	}
	if domain.Status == models.DomainStatusDeleted {
		named, err := h.domains.FindActiveByNames(ctx, []string{domain.Name})
		if err != nil {
			recordPushError(ctx, fmt.Errorf("load domain to send again: %w", err))
			return
		}
		again := slices.IndexFunc(named, func(d models.Domain) bool { return d.AccountID == e.AccountID })
		if again < 0 {
			h.resendRemoval(ctx, Event{Type: EventDomainDeleted, AccountID: e.AccountID, Domain: domain}, len(named) > 0)
			if len(named) == 0 {
				return
			}
			// The removal may have taken the site of the new owner along.
			again = 0
		}
		domain = &named[again]
	}
	h.onDomainSSLChanged(ctx, Event{Type: EventDomainUpdated, AccountID: domain.AccountID, Domain: domain})
}

// resendRemoval withdraws a domain its account no longer has. With moved, the
// name belongs to another account, which must not keep the former owner's
// copy on the node. Finding nothing left to remove is no failure.
func (h *AgentPushHooks) resendRemoval(ctx context.Context, gone Event, moved bool) {
	removeCtx, result := backgroundAgentPushes(ctx)
	switch {
	case moved:
		h.onDomainDeleted(removeCtx, gone)
	case ctx.Value(heldTurnKey{}) != nil:
		guardResourceEvent(removeCtx, h.accounts, gone, h.onDomainDeleted)
	default:
		h.resourceTurns.deliver(removeCtx, h.accounts, gone, 0, h.onDomainDeleted)
	}
	var refused *agentRejection
	if err := result(); err != nil && (!errors.As(err, &refused) || !alreadyDeleted(refused.message)) {
		recordPushError(ctx, err)
	}
}

func (h *AgentPushHooks) resourceHandler(handle EventHandler) EventHandler {
	return h.queued(func(ctx context.Context, e Event, timeout time.Duration) {
		h.resourceTurns.deliver(ctx, h.accounts, e, timeout, handle)
	})
}

// queued runs deliver at once for a caller that waits, and otherwise in the
// caller's ordered batch or a worker of its own.
func (h *AgentPushHooks) queued(deliver func(context.Context, Event, time.Duration)) EventHandler {
	return func(parent context.Context, e Event) {
		if _, synchronous := parent.Value(pushErrorsKey{}).(*pushErrors); synchronous {
			deliver(parent, e, 0)
			return
		}
		// Only identity crosses the goroutine boundary; callers may keep
		// modifying their model while the worker reloads persisted state.
		if e.Email != nil {
			e.Email = &models.EmailAccount{ID: e.Email.ID}
		}
		if e.Subdomain != nil {
			e.Subdomain = &models.Subdomain{ID: e.Subdomain.ID}
		}
		if e.Domain != nil {
			e.Domain = &models.Domain{ID: e.Domain.ID, Name: e.Domain.Name}
		}
		if e.Account != nil {
			e.Account = &models.Account{ID: e.Account.ID, Status: e.Account.Status}
			e.User = nil
		}
		if e.NodeID != nil {
			nodeID := *e.NodeID
			e.NodeID = &nodeID
		}
		if e.Forwarder != nil {
			forwarder := *e.Forwarder
			e.Forwarder = &forwarder
		}
		if e.PreviousForwarder != nil {
			previous := *e.PreviousForwarder
			e.PreviousForwarder = &previous
		}
		if e.Database != nil {
			database := *e.Database
			e.Database = &database
		}
		if e.DatabaseUser != nil {
			user := *e.DatabaseUser
			e.DatabaseUser = &user
		}
		if e.CronJob != nil {
			cronJob := *e.CronJob
			e.CronJob = &cronJob
		}
		job := func(ctx context.Context) {
			deliver(ctx, e, h.pushTimeout)
		}
		if !deferAgentPush(parent, h.spawn, job) {
			h.spawn(func() {
				// Nested dispatch must complete while the account lock is held.
				ctx, result := backgroundAgentPushes(context.Background())
				job(ctx)
				if err := result(); err != nil {
					h.logger.WarnContext(ctx, "resource provisioning failed", "event", e.Type, "account_id", e.AccountID, "error", err)
				}
			})
		}
	}
}

func (h *DNSHooks) resourceHandler(handle EventHandler) EventHandler {
	return func(ctx context.Context, e Event) {
		if _, synchronous := ctx.Value(pushErrorsKey{}).(*pushErrors); !synchronous {
			var result func() error
			ctx, result = backgroundAgentPushes(ctx)
			defer func() {
				if err := result(); err != nil {
					slog.WarnContext(ctx, "resource DNS provisioning failed", "event", e.Type, "account_id", e.AccountID, "error", err)
				}
			}()
		}
		// The nested DomainDnsChanged push must also finish under the lock;
		// otherwise its old zone snapshot can overwrite recreated DNS later.
		h.events.resourceTurns.deliver(ctx, h.accounts, e, 0, handle)
	}
}

// maxLockedResourceDeliveries bounds the deliveries that hold a pooled
// connection and an account row lock across an agent push. A push to an
// unreachable node holds both for up to pushTimeout, and the default pool
// has 25 connections; deliveries past this bound wait without one.
const maxLockedResourceDeliveries = 8

// resourceGate orders resource deliveries inside this process before any
// of them opens a transaction: one at a time per account, and at most
// maxLockedResourceDeliveries in total. The account row lock still
// serializes deliveries across panel processes.
type resourceGate struct {
	slots chan struct{}
	mu    sync.Mutex
	turns map[uuid.UUID]*resourceTurn
	// domains holds the domain pushes under way, see trackDomain.
	domains map[string]*domainPush
}

type resourceTurn struct {
	token chan struct{}
	users int
}

type domainPush struct {
	running    int
	overlapped bool
	// events has one per account: the name can move between them meanwhile.
	events []Event
}

func newResourceGate() *resourceGate {
	return &resourceGate{
		slots:   make(chan struct{}, maxLockedResourceDeliveries),
		turns:   make(map[uuid.UUID]*resourceTurn),
		domains: make(map[string]*domainPush),
	}
}

// enter waits for account's turn and a free slot. The returned release must
// be called once the delivery has finished.
func (g *resourceGate) enter(ctx context.Context, account uuid.UUID) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	turn := g.turns[account]
	if turn == nil {
		turn = &resourceTurn{token: make(chan struct{}, 1)}
		g.turns[account] = turn
	}
	turn.users++
	g.mu.Unlock()
	leave := func() {
		g.mu.Lock()
		turn.users--
		if turn.users == 0 {
			delete(g.turns, account)
		}
		g.mu.Unlock()
	}
	select {
	case turn.token <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	select {
	case g.slots <- struct{}{}:
	case <-ctx.Done():
		<-turn.token
		leave()
		return nil, ctx.Err()
	}
	release = func() {
		<-g.slots
		<-turn.token
		leave()
	}
	// A ready slot and cancellation can win the same select. Do not
	// admit canceled work just because capacity became available too.
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (g *resourceGate) deliver(ctx context.Context, accounts *repo.AccountRepo, e Event, timeout time.Duration, handle EventHandler) {
	release, err := g.enter(ctx, e.AccountID)
	if err != nil {
		err = fmt.Errorf("wait for resource delivery turn: %w", err)
		recordPushError(ctx, err)
		slog.WarnContext(ctx, "resource event not delivered", "event", e.Type, "account_id", e.AccountID, "error", err)
		return
	}
	defer release()
	// Queueing behind another account must not consume the attempt's
	// timeout. Synchronous callers still bound the wait with their context.
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	guardResourceEvent(context.WithValue(ctx, heldTurnKey{}, e.AccountID), accounts, e, handle)
}

// pushDomain runs send and returns the events to correct when it was the last
// of several pushes of name that were under way together.
func (g *resourceGate) pushDomain(name string, events []Event, send func()) (resend []Event) {
	g.mu.Lock()
	push := g.domains[name]
	if push == nil {
		push = &domainPush{}
		g.domains[name] = push
	}
	push.running++
	push.overlapped = push.overlapped || push.running > 1
	for _, e := range events {
		push.events = slices.DeleteFunc(push.events, func(other Event) bool { return other.AccountID == e.AccountID })
		push.events = append(push.events, e)
	}
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		push.running--
		if push.running == 0 {
			delete(g.domains, name)
			if push.overlapped {
				resend = push.events
			}
		}
	}()
	send()
	return
}
