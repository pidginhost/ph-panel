package service_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Every message with the whole account carries the choice. Without one the
// field is absent, so that the node keeps what it has.
func TestTenantCarriesRevisions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := newStaticPushFixture(t, db)
	planID := seedPlan(t, 1024, 100, 5, 128, 2048)
	t.Cleanup(func() { _, _ = db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID) })
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, f.accountID, planID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	resync := service.NewNodePushService(db, nil, events).WithPusher(pusher)
	account := func() *models.Account {
		a, err := repo.NewAccountRepo(db).FindByID(t.Context(), f.accountID)
		require.NoError(t, err)
		return a
	}
	emit := func(typ service.EventType) func(context.Context) error {
		return func(ctx context.Context) error {
			ctx, result := service.SynchronousAgentPushes(ctx)
			events.Emit(ctx, service.Event{Type: typ, AccountID: f.accountID, Account: account(), User: &models.User{Username: "alice"}})
			return result()
		}
	}
	senders := []struct {
		name string
		sent int
		send func(context.Context) error
	}{
		{"create", 1, emit(service.EventAccountCreated)},
		{"update", 1, emit(service.EventAccountUpdated)},
		// The first message of a replay and the event that follows it.
		{"full sync of the node", 2, func(ctx context.Context) error { return resync.PushNodeState(ctx, f.nodeID) }},
		{"full sync of the account", 2, func(ctx context.Context) error { return resync.PushAccountState(ctx, f.accountID) }},
	}
	keep := func(n uint32) *uint32 { return &n }
	for _, tc := range []struct {
		name string
		want *uint32
		set  func() error
	}{
		{"no choice", nil, func() error { return nil }},
		{"on", keep(5), func() error {
			_, err := repo.NewStaticRevisionsRepo(db).Set(t.Context(), f.accountID, true)
			return err
		}},
		{"off", keep(0), func() error {
			_, err := repo.NewStaticRevisionsRepo(db).Set(t.Context(), f.accountID, false)
			return err
		}},
	} {
		require.NoError(t, tc.set())
		for _, s := range senders {
			t.Run(tc.name+"/"+s.name, func(t *testing.T) {
				before := len(stub.snapshotRequests())
				require.NoError(t, s.send(t.Context()))
				var tenants []*agentv1.Tenant
				for _, req := range stub.snapshotRequests()[before:] {
					if req.GetTenant() != nil {
						tenants = append(tenants, req.GetTenant())
					}
				}
				require.Len(t, tenants, s.sent)
				for _, tenant := range tenants {
					if tc.want == nil {
						assert.Nil(t, tenant.GetStaticRevisions())
						continue
					}
					require.NotNil(t, tenant.GetStaticRevisions())
					assert.Equal(t, *tc.want, tenant.GetStaticRevisions().GetKeep())
				}
			})
		}
	}
}

// A resync reads every account of the node before it sends the first. A
// choice made in between must not be undone on the node.
func TestResyncSendsTheChoiceMadeMeanwhile(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := newStaticPushFixture(t, db)
	second := seedAccountOnNode(t, f.nodeID)
	accounts := []uuid.UUID{f.accountID, second}
	revisions := repo.NewStaticRevisionsRepo(db)
	for _, id := range accounts {
		_, err := revisions.Set(t.Context(), id, false)
		require.NoError(t, err)
	}
	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	events := service.NewEventDispatcher()
	// Runs between the first account's message and the second's.
	events.On(service.EventAccountCreated, func(ctx context.Context, e service.Event) {
		for _, id := range accounts {
			if id != e.AccountID {
				_, err := revisions.Set(ctx, id, true)
				assert.NoError(t, err)
			}
		}
	})
	require.NoError(t, service.NewNodePushService(db, nil, events).WithPusher(pusher).PushNodeState(t.Context(), f.nodeID))
	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 2)
	assert.EqualValues(t, 0, reqs[0].GetTenant().GetStaticRevisions().GetKeep())
	assert.EqualValues(t, 5, reqs[1].GetTenant().GetStaticRevisions().GetKeep())
}

// A choice that cannot be read fails the message like any other state.
func TestTenantCreateFailsWithoutTheRevisionsChoice(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := newStaticPushFixture(t, db)
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	// A table of this connection only hides the real one.
	broken := openPusherTestDB(t)
	broken.SetMaxOpenConns(1)
	_, err = broken.Exec(`CREATE TEMP TABLE static_revisions (unrelated int)`)
	require.NoError(t, err)
	req, err := service.NewAgentPushHooks(nil, broken, nil, quietLogger()).TenantCreateRequest(t.Context(), f.accountID, account, "alice", nil)
	require.ErrorContains(t, err, "static revisions")
	require.Nil(t, req)
}

// confirmedChoice stores a choice that the account's node confirmed.
func confirmedChoice(t *testing.T, db *sql.DB, accountID uuid.UUID) func() *models.StaticRevisions {
	t.Helper()
	r := repo.NewStaticRevisionsRepo(db)
	_, err := r.Set(t.Context(), accountID, false)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE static_revisions SET confirmed_version=version WHERE account_id=$1`, accountID)
	require.NoError(t, err)
	return func() *models.StaticRevisions {
		s, err := r.Find(t.Context(), accountID)
		require.NoError(t, err)
		require.NotNil(t, s)
		return s
	}
}

func TestReopenOnNodeChange(t *testing.T) {
	t.Run("move", func(t *testing.T) {
		m := newStaticMove(t)
		stored := confirmedChoice(t, m.db, m.account)
		require.False(t, stored().Pending())
		_, err := m.svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: m.account, ToNodeID: m.dest})
		require.NoError(t, err)
		require.Equal(t, m.dest, *m.stored(t).NodeID)
		assert.True(t, stored().Pending())
		assert.False(t, stored().Enabled, "the choice goes with the account")
	})
	// The snapshot may hold versions the choice has the node remove, also
	// when the restore fails halfway.
	for _, name := range []string{"restore", "failed restore"} {
		t.Run(name, func(t *testing.T) {
			if testing.Short() {
				t.Skip("skipping integration test")
			}
			agent := &backupProvisioning{}
			if name == "failed restore" {
				agent.restoreErr = context.DeadlineExceeded
			}
			f := newRestoreFixture(t, agent, nil)
			stored := confirmedChoice(t, f.db, f.accountID)
			req := selfRestore(f.catalogID)
			job, err := f.svc.Start(t.Context(), req)
			require.NoError(t, err)
			require.False(t, stored().Pending(), "nothing was touched yet")
			_, err = f.svc.Run(t.Context(), job, req)
			require.Equal(t, name == "failed restore", err != nil, "%v", err)
			assert.True(t, stored().Pending())
			assert.False(t, stored().Enabled)
		})
	}
	t.Run("restore of paths", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping integration test")
		}
		f := newRestoreFixture(t, &backupProvisioning{}, nil)
		suspendFixtureAccount(t, f.db, f.accountID)
		stored := confirmedChoice(t, f.db, f.accountID)
		_, err := service.NewRestoreServiceFromPusher(f.db, quietLogger(), nil, nil, nil).Restore(t.Context(), f.accountID,
			service.RestorePathsRequest{SnapshotID: "snap-1", Paths: []string{"/home/u/x"},
				RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES, Mode: agentv1.RestoreMode_RESTORE_MODE_OVERWRITE})
		require.Error(t, err, "the fixture's node has no address")
		assert.True(t, stored().Pending())
	})
}

// A restore holds the account suspended, so its choice waits for the end.
func TestRevisionsWaitForTheRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	events := service.NewEventDispatcher()
	f := newRestoreFixture(t, &backupProvisioning{}, events)
	stored := confirmedChoice(t, f.db, f.accountID)
	claimed := func() bool {
		tx, err := f.db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		defer tx.Rollback() //nolint:errcheck
		claims, err := repo.NewStaticRevisionsRepo(tx).Due(t.Context(), 1000, time.Hour)
		require.NoError(t, err)
		for _, c := range claims {
			if c.AccountID == f.accountID {
				return true
			}
		}
		return false
	}
	req := selfRestore(f.catalogID)
	f.svc.WithStaticSites(func(context.Context, uuid.UUID) error {
		assert.True(t, stored().Pending())
		assert.False(t, claimed(), "the account is not back yet")
		return nil
	})
	job, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	_, err = f.svc.Run(t.Context(), job, req)
	require.NoError(t, err)
	assert.True(t, claimed())
}
