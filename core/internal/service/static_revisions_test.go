package service_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// lockProbe records the messages and whether the account row was locked while
// the node handled each.
type lockProbe struct {
	recordingProvisioning
	db     *sql.DB
	mu     sync.Mutex
	locked []bool
}

func (p *lockProbe) ApplyChange(ctx context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	var id string
	err := p.db.QueryRow(`SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, req.TenantId).Scan(&id)
	var pgErr *pq.Error
	p.mu.Lock()
	p.locked = append(p.locked, errors.As(err, &pgErr) && pgErr.Code == "55P03")
	p.mu.Unlock()
	return p.recordingProvisioning.ApplyChange(ctx, req)
}

// revisionsPush is an account on a node, with the hooks that push to it.
type revisionsPush struct {
	*staticPushFixture
	node   *lockProbe
	pusher *service.ApplyChangePusher
	events *service.EventDispatcher
	resync *service.NodePushService
}

func newRevisionsPush(t *testing.T) *revisionsPush {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := &revisionsPush{staticPushFixture: newStaticPushFixture(t, db), node: &lockProbe{db: db}, events: service.NewEventDispatcher()}
	planID := seedPlan(t, 1024, 100, 5, 128, 2048)
	t.Cleanup(func() { _, _ = db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID) })
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, f.accountID, planID)
	require.NoError(t, err)
	f.pusher = service.NewApplyChangePusher(db, quietLogger(), nil)
	f.pusher.WithDialer(startRecordingStub(t, f.node))
	service.RegisterAgentPushHooks(f.events, service.NewAgentPushHooks(f.pusher, db, nil, quietLogger()))
	f.resync = service.NewNodePushService(db, nil, f.events).WithPusher(f.pusher)
	return f
}

func (f *revisionsPush) account(t *testing.T) *models.Account {
	t.Helper()
	a, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	return a
}

func (f *revisionsPush) choose(t *testing.T, enabled bool) {
	t.Helper()
	_, err := repo.NewStaticRevisionsRepo(f.db).Set(t.Context(), f.accountID, enabled)
	require.NoError(t, err)
}

// emit sends an event the way account creation and account edits do.
func (f *revisionsPush) emit(t *testing.T, events *service.EventDispatcher, typ service.EventType) error {
	t.Helper()
	e := service.Event{Type: typ, AccountID: f.accountID, Account: f.account(t), User: &models.User{Username: "alice"}}
	if typ == service.EventAccountCreated {
		e.NodeID = &f.nodeID
	}
	ctx, result := service.SynchronousAgentPushes(t.Context())
	events.Emit(ctx, e)
	return result()
}

// Every push event with the whole account carries the choice, while the
// account is locked, so that the last message has the last choice. Without a
// choice the field is absent and the node keeps what it has. So it is in the
// first message of a full sync, which is built and sent without the lock.
func TestTenantCarriesRevisions(t *testing.T) {
	f := newRevisionsPush(t)
	wiring := service.WireEvents(f.db, f.pusher, nil, "", quietLogger())
	senders := []struct {
		name     string
		unlocked int // messages before the one with the choice
		send     func(*testing.T) error
	}{
		{"create", 0, func(t *testing.T) error { return f.emit(t, f.events, service.EventAccountCreated) }},
		{"update", 0, func(t *testing.T) error { return f.emit(t, f.events, service.EventAccountUpdated) }},
		{"full sync of the node", 1, func(t *testing.T) error { return f.resync.PushNodeState(t.Context(), f.nodeID) }},
		{"full sync of the account", 1, func(t *testing.T) error { return f.resync.PushAccountState(t.Context(), f.accountID) }},
		{"repair", 0, func(t *testing.T) error { return wiring.Replay.PushAccountState(t.Context(), f.accountID) }},
	}
	keep := func(n uint32) *uint32 { return &n }
	for _, tc := range []struct {
		name string
		want *uint32
		set  func()
	}{
		{"no choice", nil, func() {}},
		{"on", keep(5), func() { f.choose(t, true) }},
		{"off", keep(0), func() { f.choose(t, false) }},
	} {
		tc.set()
		for _, s := range senders {
			t.Run(tc.name+"/"+s.name, func(t *testing.T) {
				before := len(f.node.snapshotRequests())
				require.NoError(t, s.send(t))
				sent := f.node.snapshotRequests()[before:]
				require.Len(t, sent, s.unlocked+1)
				for i, req := range sent {
					require.NotNil(t, req.GetTenant())
					got := req.GetTenant().GetStaticRevisions()
					if i < s.unlocked || tc.want == nil {
						assert.Nil(t, got)
						continue
					}
					require.NotNil(t, got)
					assert.Equal(t, *tc.want, got.GetKeep())
					assert.True(t, f.node.locked[before+i], "sent under the account's lock")
				}
			})
		}
	}
}

// A resync reads every account of the node before it sends the first. A
// choice made in between must not be undone on the node.
func TestResyncSendsTheChoiceMadeMeanwhile(t *testing.T) {
	f := newRevisionsPush(t)
	accounts := []uuid.UUID{f.accountID, seedAccountOnNode(t, f.nodeID)}
	revisions := repo.NewStaticRevisionsRepo(f.db)
	for _, id := range accounts {
		_, err := revisions.Set(t.Context(), id, false)
		require.NoError(t, err)
	}
	// Runs after the first account's messages and before the second's.
	f.events.On(service.EventAccountCreated, func(ctx context.Context, e service.Event) {
		for _, id := range accounts {
			if id != e.AccountID {
				_, err := revisions.Set(ctx, id, true)
				assert.NoError(t, err)
			}
		}
	})
	require.NoError(t, f.resync.PushNodeState(t.Context(), f.nodeID))
	reqs := f.node.snapshotRequests()
	require.Len(t, reqs, 4)
	require.Equal(t, reqs[0].TenantId, reqs[1].TenantId)
	require.Equal(t, reqs[2].TenantId, reqs[3].TenantId)
	for _, i := range []int{0, 2} {
		assert.Nil(t, reqs[i].GetTenant().GetStaticRevisions())
	}
	for i, want := range map[int]uint32{1: 0, 3: 5} {
		require.NotNil(t, reqs[i].GetTenant().GetStaticRevisions())
		assert.Equal(t, want, reqs[i].GetTenant().GetStaticRevisions().GetKeep())
	}
}

// Installers and the resync send this request later and without the
// account's lock, when the choice may be another one.
func TestTenantCreateRequestLeavesRevisionsOut(t *testing.T) {
	f := newRevisionsPush(t)
	hooks := service.NewAgentPushHooks(nil, f.db, nil, quietLogger())
	for _, set := range []func(){func() {}, func() { f.choose(t, true) }, func() { f.choose(t, false) }} {
		set()
		req, err := hooks.TenantCreateRequest(t.Context(), f.accountID, f.account(t), "alice", nil)
		require.NoError(t, err)
		assert.Nil(t, req.GetTenant().GetStaticRevisions())
	}
}

// An account created without a node is not delivered under the lock, so its
// message has no choice, should the account have a node by then.
func TestCreateWithoutANodeLeavesRevisionsOut(t *testing.T) {
	f := newRevisionsPush(t)
	f.choose(t, true)
	ctx, result := service.SynchronousAgentPushes(t.Context())
	f.events.Emit(ctx, service.Event{Type: service.EventAccountCreated, AccountID: f.accountID, Account: f.account(t), User: &models.User{Username: "alice"}})
	require.NoError(t, result())
	reqs := f.node.snapshotRequests()
	require.Len(t, reqs, 1)
	assert.Nil(t, reqs[0].GetTenant().GetStaticRevisions())
}

// A choice that cannot be read fails the push like any other state.
func TestRevisionsReadFailureFailsThePush(t *testing.T) {
	f := newRevisionsPush(t)
	hidden := "hidden_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := f.db.Exec(`CREATE SCHEMA ` + hidden + `; CREATE TABLE ` + hidden + `.static_revisions (unrelated int)`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = f.db.Exec(`DROP SCHEMA ` + hidden + ` CASCADE`) })
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	// Every connection finds that table first.
	broken, err := sql.Open("postgres", dsn+"&search_path="+hidden+",public")
	require.NoError(t, err)
	t.Cleanup(func() { _ = broken.Close() })
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, service.NewAgentPushHooks(f.pusher, broken, nil, quietLogger()))
	for _, typ := range []service.EventType{service.EventAccountCreated, service.EventAccountUpdated} {
		require.ErrorContains(t, f.emit(t, events, typ), "static revisions", typ)
	}
	assert.Empty(t, f.node.snapshotRequests())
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
		claims, err := repo.NewStaticRevisionsRepo(tx).Due(t.Context(), 1000, 1000, time.Hour)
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

// An account without a plan has no limits to send, but its choice still has to
// reach the node. The node keeps limits that a message leaves out.
func TestAccountWithoutAPlanSendsItsChoice(t *testing.T) {
	f := newRevisionsPush(t)
	_, err := f.db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	require.NoError(t, f.emit(t, f.events, service.EventAccountUpdated))
	require.Empty(t, f.node.snapshotRequests(), "nothing to say without a choice")

	f.choose(t, false)
	require.NoError(t, f.emit(t, f.events, service.EventAccountUpdated))
	sent := f.node.snapshotRequests()
	require.Len(t, sent, 1)
	assert.Equal(t, agentv1.ChangeType_UPDATE, sent[0].GetType())
	assert.Nil(t, sent[0].GetTenant().GetLimits())
	require.NotNil(t, sent[0].GetTenant().GetStaticRevisions())
	assert.Zero(t, sent[0].GetTenant().GetStaticRevisions().GetKeep())
	assert.True(t, f.node.locked[0], "sent under the account's lock")
}
