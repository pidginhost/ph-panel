package service

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Workers may run in any order. Whichever delivers last must leave the
// node with what the panel stores.
func TestLateDeliveriesSendTheStoredState(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher, hooks.pushTimeout = pusher, 5*time.Second
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	deliver := func(t *testing.T) []*agentv1.ChangeRequest {
		t.Helper()
		pusher.requests = nil
		for i := len(jobs) - 1; i >= 0; i-- {
			jobs[i]()
		}
		jobs = nil
		return pusher.requests
	}
	last := func(t *testing.T) *agentv1.ChangeRequest {
		t.Helper()
		sent := deliver(t)
		require.NotEmpty(t, sent)
		return sent[len(sent)-1]
	}

	database := &models.Database{AccountID: account, Name: "x_db", Engine: "mariadb", Username: "x_u"}
	require.NoError(t, repo.NewDatabaseRepo(db).Create(t.Context(), database))
	users := repo.NewDatabaseUserRepo(db)
	user := &models.DatabaseUser{AccountID: account, Engine: "mariadb", Username: "x_ro"}
	require.NoError(t, users.Create(t.Context(), user))

	t.Run("revoked grant", func(t *testing.T) {
		all := []models.DatabaseGrant{{DatabaseID: database.ID, Privileges: []string{"ALL"}}}
		for _, grants := range [][]models.DatabaseGrant{all, nil} {
			require.NoError(t, users.SetGrants(t.Context(), user.ID, grants))
			fresh, err := users.FindByID(t.Context(), user.ID)
			require.NoError(t, err)
			events.Emit(t.Context(), Event{Type: EventDatabaseUserUpdated, AccountID: account, DatabaseUser: fresh})
		}
		require.Empty(t, last(t).GetDatabaseUser().GetGrants())
	})

	t.Run("password with stored grants", func(t *testing.T) {
		require.NoError(t, users.SetGrants(t.Context(), user.ID, []models.DatabaseGrant{{DatabaseID: database.ID, Privileges: []string{"SELECT"}}}))
		events.Emit(t.Context(), Event{Type: EventDatabaseUserUpdated, AccountID: account, DatabaseUser: user, DatabaseUserPassword: "test-only"})
		sent := last(t).GetDatabaseUser()
		require.Equal(t, "test-only", sent.GetPassword())
		require.Len(t, sent.GetGrants(), 1)
	})

	t.Run("recreated database user", func(t *testing.T) {
		require.NoError(t, users.Delete(t.Context(), user.ID))
		events.Emit(t.Context(), Event{Type: EventDatabaseUserDeleted, AccountID: account, DatabaseUser: user})
		again := &models.DatabaseUser{AccountID: account, Engine: "mariadb", Username: "x_ro"}
		require.NoError(t, users.Create(t.Context(), again))
		events.Emit(t.Context(), Event{Type: EventDatabaseUserCreated, AccountID: account, DatabaseUser: again, DatabaseUserPassword: "test-only"})
		sent := deliver(t)
		require.Len(t, sent, 1, "the old removal must not drop the new user")
		require.Equal(t, agentv1.ChangeType_CREATE, sent[0].Type)
	})

	t.Run("database removed before its creation is sent", func(t *testing.T) {
		gone := &models.Database{AccountID: account, Name: "x_gone", Engine: "mariadb", Username: "x_gone"}
		databases := repo.NewDatabaseRepo(db)
		require.NoError(t, databases.Create(t.Context(), gone))
		events.Emit(t.Context(), Event{Type: EventDatabaseCreated, AccountID: account, Database: gone, DatabasePassword: "test-only"})
		require.NoError(t, databases.Delete(t.Context(), gone.ID))
		events.Emit(t.Context(), Event{Type: EventDatabaseDeleted, AccountID: account, Database: gone})
		sent := deliver(t)
		require.Len(t, sent, 1)
		require.Equal(t, agentv1.ChangeType_DELETE, sent[0].Type)
	})

	t.Run("disabled and removed cron job", func(t *testing.T) {
		crons := repo.NewCronJobRepo(db)
		job := &models.CronJob{AccountID: account, Schedule: "* * * * *", Command: "true", Enabled: true}
		require.NoError(t, crons.Create(t.Context(), job))
		events.Emit(t.Context(), Event{Type: EventCronJobCreated, AccountID: account, CronJob: job})
		off := *job
		off.Enabled = false
		require.NoError(t, crons.Update(t.Context(), &off))
		events.Emit(t.Context(), Event{Type: EventCronJobUpdated, AccountID: account, CronJob: &off})
		require.False(t, last(t).GetCronJob().GetEnabled())

		events.Emit(t.Context(), Event{Type: EventCronJobUpdated, AccountID: account, CronJob: &off})
		require.NoError(t, crons.Delete(t.Context(), job.ID))
		events.Emit(t.Context(), Event{Type: EventCronJobDeleted, AccountID: account, CronJob: &off})
		sent := deliver(t)
		require.Len(t, sent, 1)
		require.Equal(t, agentv1.ChangeType_DELETE, sent[0].Type)
	})

	t.Run("domain settings", func(t *testing.T) {
		domains := repo.NewDomainRepo(db)
		for _, mode := range []string{"enabled", "disabled"} {
			require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, mode))
			d, err := domains.FindByID(t.Context(), domainID)
			require.NoError(t, err)
			events.Emit(t.Context(), Event{Type: EventDomainUpdated, AccountID: account, Domain: d})
		}
		require.Equal(t, "disabled", last(t).GetDomain().GetDirectoryIndexMode())
	})

	t.Run("DNS change sent after a newer domain change", func(t *testing.T) {
		domains := repo.NewDomainRepo(db)
		require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, "enabled"))
		d, err := domains.FindByID(t.Context(), domainID)
		require.NoError(t, err)
		events.Emit(t.Context(), Event{Type: EventDomainDnsChanged, AccountID: account, Domain: d})
		require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, "disabled"))
		events.Emit(t.Context(), Event{Type: EventDomainUpdated, AccountID: account, Domain: d})
		require.Equal(t, "disabled", last(t).GetDomain().GetDirectoryIndexMode())
	})
}

// A delivery that changes DNS emits the DNS push while it holds the turn of
// its account; waiting for the turn again would never end.
func TestDNSChangeInsideADeliveryDoesNotWaitForItself(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	pusher := &statusPushRecorder{}
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher, hooks.pushTimeout = pusher, 5*time.Second
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, result := SynchronousAgentPushes(ctx)
	hooks.resourceHandler(func(ctx context.Context, _ Event) {
		events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: account, Domain: d})
	})(ctx, Event{Type: EventDomainOwnershipWithdrawn, AccountID: account, Domain: d})
	require.NoError(t, result())
	require.Len(t, pusher.requests, 1)
}

// Many DNS pushes go out at once after a nameserver change. They must not
// use up the deliveries that hold a database connection.
func TestDomainPushesDoNotUseLockedDeliverySlots(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	pusher := &statusPushRecorder{}
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher, hooks.pushTimeout = pusher, 5*time.Second
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	for range maxLockedResourceDeliveries {
		hooks.resourceTurns.slots <- struct{}{}
	}
	d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, result := SynchronousAgentPushes(ctx)
	events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: account, Domain: d})
	events.Emit(ctx, Event{Type: EventDomainUpdated, AccountID: account, Domain: d})
	require.NoError(t, result())
	require.Len(t, pusher.requests, 2)
}

func TestDomainPublicationRefusesRemovedDomain(t *testing.T) {
	db, _, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	require.NoError(t, domains.Delete(t.Context(), domainID))
	pusher := &statusPushRecorder{}
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher = pusher
	require.ErrorIs(t, hooks.PushDomainDNS(t.Context(), d), ErrAgentPush)
	require.Empty(t, pusher.requests)
}

func TestQueuedDomainWithAccountUsesStoredSettings(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	acct, err := repo.NewAccountRepo(db).FindByID(t.Context(), account)
	require.NoError(t, err)
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher = pusher
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	events.Emit(t.Context(), Event{Type: EventDomainUpdated, AccountID: account, Account: acct, Domain: d})
	require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, "disabled"))
	for _, job := range jobs {
		job()
	}
	require.Len(t, pusher.requests, 1)
	require.Equal(t, "disabled", pusher.requests[0].GetDomain().GetDirectoryIndexMode())
}

func TestDomainWorkerRecoversAndForgetsPush(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	var worker func()
	hooks.WithSpawn(func(fn func()) { worker = fn })
	ran := false
	hooks.domainHandler(func(context.Context, Event) {
		ran = true
		panic("delivery failed")
	})(t.Context(), Event{Type: EventDomainUpdated, AccountID: account, Domain: &models.Domain{ID: domainID}})
	require.NotNil(t, worker)
	require.NotPanics(t, worker)
	require.True(t, ran)
	require.Empty(t, hooks.resourceTurns.domains)
}

func TestDNSPublisherInsideAccountTurn(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	pusher := &statusPushRecorder{}
	hooks.pusher = pusher
	d := &models.Domain{ID: domainID, AccountID: account}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	release, err := hooks.resourceTurns.enter(ctx, account)
	require.NoError(t, err)
	defer release()
	require.NoError(t, hooks.PushDomainDNS(ctx, d))
	require.Len(t, pusher.requests, 1)
}

func TestQueuedAccountCreationReloadsInitialDomain(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	acct, err := repo.NewAccountRepo(db).FindByID(t.Context(), account)
	require.NoError(t, err)
	user, err := repo.NewUserRepo(db).FindByID(t.Context(), acct.UserID)
	require.NoError(t, err)
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher = pusher
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	events.Emit(t.Context(), Event{Type: EventAccountCreated, AccountID: account, Account: acct,
		User: user, NodeID: acct.NodeID, Domain: d})
	require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, "disabled"))
	for _, job := range jobs {
		job()
	}
	require.Len(t, pusher.requests, 1)
	created := pusher.requests[0].GetTenant().GetDomains()
	require.Len(t, created, 1)
	require.Equal(t, "disabled", created[0].GetDirectoryIndexMode())
}

// heldPusher keeps the first domain update from the node until release.
type heldPusher struct {
	mu       sync.Mutex
	arrived  []*agentv1.ChangeRequest
	held     bool
	atNode   chan struct{}
	released chan struct{}
}

func (p *heldPusher) PushWithRetry(_ context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
	p.mu.Lock()
	hold := !p.held
	p.held = true
	p.mu.Unlock()
	if hold {
		close(p.atNode)
		<-p.released
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.arrived = append(p.arrived, req)
	return &agentv1.ChangeResult{Success: true}, nil
}

// A push that hangs on its way must not hold up later ones, and must not
// leave the node with what it carried once they have arrived.
func TestOvertakenDomainPushIsPutRight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, db *sql.DB, d *models.Domain) Event
		check  func(t *testing.T, d *models.Domain, last *agentv1.ChangeRequest)
	}{
		{"newer settings", func(t *testing.T, db *sql.DB, d *models.Domain) Event {
			require.NoError(t, repo.NewDomainRepo(db).SetDirectoryIndexMode(t.Context(), d.ID, "disabled"))
			return Event{Type: EventDomainUpdated, Domain: d}
		}, func(t *testing.T, _ *models.Domain, last *agentv1.ChangeRequest) {
			require.Equal(t, "disabled", last.GetDomain().GetDirectoryIndexMode())
		}},
		{"removed domain", func(t *testing.T, db *sql.DB, d *models.Domain) Event {
			require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), d.ID))
			return Event{Type: EventDomainDeleted, Domain: d}
		}, func(t *testing.T, d *models.Domain, last *agentv1.ChangeRequest) {
			require.Equal(t, agentv1.ChangeType_DELETE, last.Type)
			require.Equal(t, d.Name, last.GetDomain().GetName())
		}},
		{"removed and added again", func(t *testing.T, db *sql.DB, d *models.Domain) Event {
			domains := repo.NewDomainRepo(db)
			require.NoError(t, domains.Delete(t.Context(), d.ID))
			again := &models.Domain{AccountID: d.AccountID, Name: d.Name, Type: d.Type, DocumentRoot: "/home/test/again", Status: models.DomainStatusActive}
			require.NoError(t, domains.Create(t.Context(), again))
			return Event{Type: EventDomainCreated, Domain: again}
		}, func(t *testing.T, _ *models.Domain, last *agentv1.ChangeRequest) {
			require.Equal(t, agentv1.ChangeType_UPDATE, last.Type)
			require.Equal(t, "/home/test/again", last.GetDomain().GetDocumentRoot())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, account, domainID := resourceEventFixture(t)
			pusher := &heldPusher{atNode: make(chan struct{}), released: make(chan struct{})}
			var workers sync.WaitGroup
			hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
			hooks.pusher, hooks.pushTimeout = pusher, 5*time.Second
			hooks.WithSpawn(func(fn func()) { workers.Go(fn) })
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
			require.NoError(t, err)

			events.Emit(t.Context(), Event{Type: EventDomainUpdated, AccountID: account, Domain: d})
			<-pusher.atNode
			next := tc.change(t, db, d)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx, result := SynchronousAgentPushes(ctx)
			next.AccountID = account
			events.Emit(ctx, next)
			require.NoError(t, result(), "a hanging push must not hold up the next one")
			close(pusher.released)
			workers.Wait()
			require.NotEmpty(t, pusher.arrived)
			tc.check(t, d, pusher.arrived[len(pusher.arrived)-1])
			require.Empty(t, hooks.resourceTurns.domains)
		})
	}
}

// Mail DNS publishes in an after-lock callback. Its push can itself be
// overtaken, after the account transaction has already ended.
func TestOvertakenMailDNSAfterResourceLock(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	pusher := &statusPushRecorder{}
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher = pusher
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, result := SynchronousAgentPushes(ctx)
	hooks.resourceHandler(func(ctx context.Context, e Event) {
		runAfterResourceLock(ctx, func() {
			hooks.domainHandler(func(ctx context.Context, old Event) {
				require.NoError(t, domains.SetDirectoryIndexMode(ctx, domainID, "disabled"))
				require.NoError(t, hooks.PushDomainDNS(ctx, d))
				hooks.onDomainSSLChanged(ctx, old)
			})(ctx, e)
		})
	})(ctx, Event{Type: EventDomainCreated, AccountID: account, Domain: d})
	require.NoError(t, result())
	require.Len(t, pusher.requests, 3)
	require.NotEqual(t, "disabled", pusher.requests[1].GetDomain().GetDirectoryIndexMode())
	require.Equal(t, "disabled", pusher.requests[2].GetDomain().GetDirectoryIndexMode())
	require.Empty(t, hooks.resourceTurns.domains)
}

func TestDomainOverlapUsesCanonicalIdentity(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	for _, name := range []string{"", strings.ToUpper(d.Name) + "."} {
		require.NoError(t, domains.SetDirectoryIndexMode(t.Context(), domainID, "enabled"))
		pusher := &statusPushRecorder{}
		hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
		hooks.pusher = pusher
		ctx, result := SynchronousAgentPushes(t.Context())
		hooks.domainHandler(func(ctx context.Context, old Event) {
			require.NoError(t, domains.SetDirectoryIndexMode(ctx, domainID, "disabled"))
			require.NoError(t, hooks.PushDomainDNS(ctx, d))
			hooks.onDomainSSLChanged(ctx, old)
		})(ctx, Event{Type: EventDomainUpdated, AccountID: account, Domain: &models.Domain{ID: domainID, Name: name}})
		require.NoError(t, result())
		require.Len(t, pusher.requests, 3, "name %q", name)
		require.Equal(t, "disabled", pusher.requests[2].GetDomain().GetDirectoryIndexMode())
	}
}

func TestDomainCorrectionOvertakenByAnotherEdit(t *testing.T) {
	db, _, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	var arrivals []string
	calls := 0
	hooks.pusher = resourcePushFunc(func(ctx context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		calls++
		require.LessOrEqual(t, calls, 5, "a correction must not trigger itself")
		// Overtake both the original and the first corrective push.
		if calls == 1 || calls == 3 {
			mode := "disabled"
			if calls == 3 {
				mode = "enabled"
			}
			require.NoError(t, domains.SetDirectoryIndexMode(ctx, domainID, mode))
			require.NoError(t, hooks.PushDomainDNS(ctx, d))
		}
		arrivals = append(arrivals, req.GetDomain().GetDirectoryIndexMode())
		return &agentv1.ChangeResult{Success: true}, nil
	})
	require.NoError(t, hooks.PushDomainDNS(t.Context(), d))
	require.Equal(t, []string{"disabled", d.DirectoryIndexMode, "enabled", "disabled", "enabled"}, arrivals)
	require.Empty(t, hooks.resourceTurns.domains)
}

// DNS holds a shared domain lock before it reads account placement.
// A delivery already holding the account must be able to read that domain.
func TestInitialDomainDeliveryAlongsideDNS(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	_, err = tx.ExecContext(t.Context(), "SELECT id FROM domains WHERE id=$1 FOR SHARE", domainID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ctx, result := SynchronousAgentPushes(ctx)
	var sent *models.Domain
	guardResourceEvent(ctx, repo.NewAccountRepo(db), Event{
		Type: EventAccountCreated, AccountID: account, Domain: &models.Domain{ID: domainID},
	}, func(_ context.Context, e Event) { sent = e.Domain })
	require.NoError(t, result())
	require.NotNil(t, sent)
	require.Equal(t, domainID, sent.ID)
}

// refusingPusher answers removals like a node that no longer has the domain.
type refusingPusher struct {
	heldPusher
	reason string
}

func (p *refusingPusher) PushWithRetry(ctx context.Context, node uuid.UUID, req *agentv1.ChangeRequest, policy RetryPolicy) (*agentv1.ChangeResult, error) {
	result, err := p.heldPusher.PushWithRetry(ctx, node, req, policy)
	if req.Type == agentv1.ChangeType_DELETE {
		return &agentv1.ChangeResult{Message: p.reason}, nil
	}
	return result, err
}

// A name can move to another account while a push of the first is under way.
// Whoever finishes last, the first account must not keep a copy on the node.
func TestOvertakenPushOfMovedDomainLeavesOneOwner(t *testing.T) {
	for _, late := range []string{"former owner", "new owner"} {
		t.Run(late, func(t *testing.T) {
			db, former, domainID := resourceEventFixture(t)
			_, owner, _ := resourceEventFixture(t)
			domains := repo.NewDomainRepo(db)
			old, err := domains.FindByID(t.Context(), domainID)
			require.NoError(t, err)
			pusher := &refusingPusher{heldPusher{atNode: make(chan struct{}), released: make(chan struct{})}, "domain not found for delete: " + old.Name}
			var workers sync.WaitGroup
			hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
			hooks.pusher, hooks.pushTimeout = pusher, 5*time.Second
			hooks.WithSpawn(func(fn func()) { workers.Go(fn) })
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			move := func() Event {
				require.NoError(t, domains.Delete(t.Context(), old.ID))
				moved := &models.Domain{AccountID: owner, Name: old.Name, Type: old.Type, DocumentRoot: "/home/test/moved", Status: models.DomainStatusActive}
				require.NoError(t, domains.Create(t.Context(), moved))
				return Event{Type: EventDomainCreated, AccountID: owner, Domain: moved}
			}
			first := Event{Type: EventDomainCreated, AccountID: former, Domain: old}
			second := first
			if late == "new owner" {
				first = move()
			}
			events.Emit(t.Context(), first)
			<-pusher.atNode
			if late == "former owner" {
				second = move()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx, result := SynchronousAgentPushes(ctx)
			events.Emit(ctx, second)
			require.NoError(t, result())
			close(pusher.released)
			workers.Wait()

			removed := false
			for _, req := range pusher.arrived {
				if req.TenantId == former.String() {
					removed = req.Type == agentv1.ChangeType_DELETE
				}
			}
			require.True(t, removed, "the former owner's last change must be the removal")
			last := pusher.arrived[len(pusher.arrived)-1]
			require.Equal(t, owner.String(), last.TenantId)
			require.Equal(t, "/home/test/moved", last.GetDomain().GetDocumentRoot())
		})
	}
}

// Sending a removal again finds nothing left to remove. That is no failure
// for a caller that waits; any other refusal is.
func TestRepeatedRemovalAcceptsAnEmptyNode(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	domains := repo.NewDomainRepo(db)
	d, err := domains.FindByID(t.Context(), domainID)
	require.NoError(t, err)
	require.NoError(t, domains.Delete(t.Context(), d.ID))
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	for reason, failed := range map[string]bool{
		"domain not found for delete: " + d.Name: false,
		"tenant not found: " + account.String():  false,
		"web: nginx did not reload":              true,
	} {
		hooks.pusher, hooks.pushTimeout = &refusingPusher{heldPusher{held: true}, reason}, 5*time.Second
		ctx, result := SynchronousAgentPushes(t.Context())
		hooks.resendDomain(ctx, Event{Type: EventDomainDeleted, AccountID: account, Domain: d})
		require.Equal(t, failed, result() != nil, reason)
	}
}
