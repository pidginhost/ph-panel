package service

import (
	"context"
	"log/slog"
	"testing"
	"time"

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

func TestDomainWorkerRecoversAndReleasesTurn(t *testing.T) {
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
	require.Empty(t, hooks.resourceTurns.turns)
}

func TestDNSPublisherInsideAccountTurn(t *testing.T) {
	db, account, domainID := resourceEventFixture(t)
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	pusher := &statusPushRecorder{}
	hooks.pusher = pusher
	d := &models.Domain{ID: domainID, AccountID: account}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	hooks.resourceTurns.inTurn(ctx, hooks.resourceTurns.turn, Event{AccountID: account}, 0, func(ctx context.Context) {
		require.NoError(t, hooks.PushDomainDNS(ctx, d))
	})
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
