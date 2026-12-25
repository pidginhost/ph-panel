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
		"domain not found for delete: " + d.Name:         false,
		"tenant not found: " + account.String():          false,
		"web: nginx did not reload":                      true,
		"tenant not found in routing table":              true,
		"domain not found for delete: other.example.com": true,
	} {
		hooks.pusher, hooks.pushTimeout = &refusingPusher{heldPusher{held: true}, reason}, 5*time.Second
		ctx, result := SynchronousAgentPushes(t.Context())
		hooks.resendDomain(ctx, d.Name, domainOwners{account: d.ID})
		require.Equal(t, failed, result() != nil, reason)
	}
}

func TestMovedDomainCorrectionProtectsBothOwners(t *testing.T) {
	db, former, id := resourceEventFixture(t)
	_, owner, _ := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	ctx, result := SynchronousAgentPushes(t.Context())
	old, err := hooks.domains.FindByID(ctx, id)
	require.NoError(t, err)
	require.NoError(t, hooks.domains.Delete(ctx, id))
	moved := &models.Domain{AccountID: owner, Name: old.Name, Type: old.Type, DocumentRoot: "/home/test/moved", Status: models.DomainStatusActive}
	require.NoError(t, hooks.domains.Create(ctx, moved))

	var sent []*agentv1.ChangeRequest
	hooks.pusher = resourcePushFunc(func(ctx context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		sent = append(sent, req)
		if req.Type == agentv1.ChangeType_DELETE {
			// A create takes this lock before admitting the name.
			_, err := db.ExecContext(ctx, "SELECT id FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT", former)
			var lockErr interface{ SQLState() string }
			require.ErrorAs(t, err, &lockErr)
			require.Equal(t, "55P03", lockErr.SQLState())
			require.NoError(t, hooks.domains.SetDirectoryIndexMode(ctx, moved.ID, "disabled"))
		}
		return &agentv1.ChangeResult{Success: true}, nil
	})
	gone := Event{Type: EventDomainDeleted, AccountID: former, Domain: old}
	hooks.resendDomain(ctx, old.Name, domainOwners{former: id})
	require.NoError(t, result())
	require.Len(t, sent, 2)
	require.Equal(t, agentv1.ChangeType_DELETE, sent[0].Type)
	require.Equal(t, former.String(), sent[0].TenantId)
	// The node may have refused the original CREATE while the old copy existed.
	require.Equal(t, agentv1.ChangeType_CREATE, sent[1].Type)
	require.Equal(t, owner.String(), sent[1].TenantId)
	require.Equal(t, "disabled", sent[1].GetDomain().GetDirectoryIndexMode())

	// A correction inside another account's turn cannot queue for a
	// second turn. A refusal must still reach the waiting caller.
	release, err := hooks.resourceTurns.enter(ctx, former)
	require.NoError(t, err)
	hooks.pushTimeout = 2 * time.Second
	hooks.pusher = &refusingPusher{heldPusher{held: true}, "web: reload failed"}
	other, failure := SynchronousAgentPushes(t.Context())
	hooks.resourceHandler(func(ctx context.Context, _ Event) {
		runAfterResourceLock(ctx, func() {
			hooks.resendDomain(ctx, old.Name, domainOwners{former: id})
		})
	})(other, Event{Type: EventDomainUpdated, AccountID: owner, Domain: moved})
	release()
	require.ErrorIs(t, failure(), errAgentPushRejected)

	require.NoError(t, hooks.domains.Delete(ctx, moved.ID))
	back := &models.Domain{AccountID: former, Name: old.Name, Type: old.Type, Status: models.DomainStatusActive}
	require.NoError(t, hooks.domains.Create(ctx, back))
	recorder := &statusPushRecorder{}
	hooks.pusher = recorder
	require.NoError(t, hooks.resendRemoval(ctx, gone))
	require.NoError(t, result())
	require.Empty(t, recorder.requests, "a stale move must not remove a reclaimed site")
}

func TestCorrectionTracksOwnerDiscoveredDuringResend(t *testing.T) {
	db, former, id := resourceEventFixture(t)
	_, middle, _ := resourceEventFixture(t)
	_, owner, _ := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	ctx, result := SynchronousAgentPushes(t.Context())
	old, err := hooks.domains.FindByID(ctx, id)
	require.NoError(t, err)
	move := func(from *models.Domain, to uuid.UUID) *models.Domain {
		require.NoError(t, hooks.domains.Delete(ctx, from.ID))
		d := &models.Domain{AccountID: to, Name: old.Name, Type: old.Type, Status: models.DomainStatusActive}
		require.NoError(t, hooks.domains.Create(ctx, d))
		return d
	}
	var moved *models.Domain
	var sent []*agentv1.ChangeRequest
	hooks.pusher = resourcePushFunc(func(ctx context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		if req.TenantId == middle.String() && req.Type != agentv1.ChangeType_DELETE {
			require.NoError(t, hooks.PushDomainDNS(ctx, move(moved, owner)))
		}
		sent = append(sent, req)
		return &agentv1.ChangeResult{Success: true}, nil
	})
	hooks.domainHandler(func(ctx context.Context, _ Event) {
		require.NoError(t, hooks.PushDomainDNS(ctx, old))
		moved = move(old, middle)
	})(ctx, Event{Type: EventDomainUpdated, AccountID: former, Domain: old})
	require.NoError(t, result())
	var middleChanges []agentv1.ChangeType
	removed := 0
	for _, req := range sent {
		if req.TenantId == former.String() && req.Type == agentv1.ChangeType_DELETE {
			removed++
		}
		if req.TenantId == middle.String() {
			middleChanges = append(middleChanges, req.Type)
		}
	}
	require.Equal(t, 1, removed, "later edits should not keep removing a retired owner")
	require.Equal(t, []agentv1.ChangeType{agentv1.ChangeType_CREATE, agentv1.ChangeType_DELETE}, middleChanges)
	require.Equal(t, owner.String(), sent[len(sent)-1].TenantId)
	require.Empty(t, hooks.resourceTurns.domains)
}

func TestDomainOverlapSnapshotsWaitingCallerIdentity(t *testing.T) {
	db, former, id := resourceEventFixture(t)
	_, owner, _ := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	pusher := &statusPushRecorder{}
	hooks.pusher = pusher
	ctx, result := SynchronousAgentPushes(t.Context())
	old, err := hooks.domains.FindByID(ctx, id)
	require.NoError(t, err)
	require.NoError(t, hooks.domains.Delete(ctx, id))
	moved := &models.Domain{AccountID: owner, Name: old.Name, Type: old.Type, Status: models.DomainStatusActive}
	require.NoError(t, hooks.domains.Create(ctx, moved))
	hooks.domainHandler(func(ctx context.Context, _ Event) {
		hooks.domainHandler(hooks.onDomainCreated)(ctx, Event{Type: EventDomainCreated, AccountID: former, Domain: old})
		// Once the nested call returns its caller can reuse the model.
		old.ID = uuid.New()
	})(ctx, Event{Type: EventDomainCreated, AccountID: owner, Domain: moved})
	require.NoError(t, result())
	require.Len(t, pusher.requests, 2)
	require.Equal(t, former.String(), pusher.requests[0].TenantId)
	require.Equal(t, agentv1.ChangeType_DELETE, pusher.requests[0].Type)
	require.Equal(t, owner.String(), pusher.requests[1].TenantId)
}

func TestOvertakenCorrectionReleasesCanceledCaller(t *testing.T) {
	db, _, id := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	d, err := hooks.domains.FindByID(t.Context(), id)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var pending []func()
	hooks.WithSpawn(func(fn func()) { pending = append(pending, fn) })
	var calls int
	var last string
	hooks.pusher = resourcePushFunc(func(push context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		calls++
		switch calls {
		case 1:
			require.NoError(t, hooks.PushDomainDNS(push, d))
		case 3:
			require.NoError(t, hooks.domains.SetDirectoryIndexMode(push, id, "disabled"))
			require.NoError(t, hooks.PushDomainDNS(push, d))
			cancel()
		}
		last = req.GetDomain().GetDirectoryIndexMode()
		return &agentv1.ChangeResult{Success: true}, nil
	})
	require.ErrorIs(t, hooks.PushDomainDNS(ctx, d), context.Canceled)
	require.Len(t, pending, 1)
	require.NotEqual(t, "disabled", last)
	pending[0]()
	require.Equal(t, "disabled", last)
	require.Empty(t, hooks.resourceTurns.domains)
}

func TestMovedDomainBecomesDedicatedAlias(t *testing.T) {
	db, former, id := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	ctx, result := SynchronousAgentPushes(t.Context())
	old, err := hooks.domains.FindByID(ctx, id)
	require.NoError(t, err)
	require.NoError(t, hooks.domains.Delete(ctx, id))

	node, user, owner := uuid.New(), uuid.New(), uuid.New()
	_, err = db.ExecContext(ctx, `INSERT INTO nodes (id, name, hostname, ip_address, node_type)
		VALUES ($1, $2, $2, '192.0.2.11', 'static')`, node, node.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []struct {
			sql string
			id  uuid.UUID
		}{
			{"DELETE FROM accounts WHERE id=$1", owner},
			{"DELETE FROM users WHERE id=$1", user},
			{"DELETE FROM nodes WHERE id=$1", node},
		} {
			_, err := db.Exec(q.sql, q.id)
			require.NoError(t, err)
		}
	})
	_, err = db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $2, $3, $4, '/home/test', 'static', 'static', '')`, owner, user, node, owner.String()+".example.com")
	require.NoError(t, err)
	site := &models.Domain{AccountID: owner, Name: owner.String() + ".example.com", Type: models.DomainTypeMain, Status: models.DomainStatusActive}
	require.NoError(t, NewLimitChecker(db).AddDomain(ctx, site))
	require.NoError(t, hooks.domains.Create(ctx, &models.Domain{
		AccountID: owner, Name: old.Name, Type: models.DomainTypeParked, Status: models.DomainStatusActive,
		AliasTargetDomainID: &site.ID, DocumentRoot: site.DocumentRoot,
	}))

	pusher := &statusPushRecorder{}
	hooks.pusher = pusher
	hooks.resendDomain(ctx, old.Name, domainOwners{former: id})
	require.NoError(t, result())
	require.Len(t, pusher.requests, 2)
	require.Equal(t, agentv1.ChangeType_DELETE, pusher.requests[0].Type)
	require.Equal(t, owner.String(), pusher.requests[1].TenantId)
	require.Equal(t, site.Name, pusher.requests[1].GetDomain().GetName())
	require.Equal(t, []string{old.Name}, pusher.requests[1].GetDomain().GetAliases())
}

// A correction can finish before another push. The last caller must
// inherit the account discovered by that correction as well as its own.
func TestDomainPushHandsOffUnfinishedCorrections(t *testing.T) {
	gate := newResourceGate()
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	const name = "site.example.com"
	done := make(chan domainOwners, 1)
	started, release := make(chan struct{}), make(chan struct{})
	go func() {
		done <- gate.pushDomain(name, domainOwners{a: first}, func() {
			close(started)
			<-release
		})
	}()
	<-started
	owners := domainOwners{b: second}
	next := gate.pushDomain(name, owners, func() { owners[c] = third })
	close(release)
	require.Empty(t, next)
	require.Equal(t, domainOwners{a: first, b: second, c: third}, <-done)
	require.Empty(t, gate.pushDomain(name, domainOwners{a: first}, func() {}))
	require.Empty(t, gate.domains)
}
