package service_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// fakeRestoreAgent collects calls and yields canned responses for
// the three new agent RPCs. It also captures the order against the
// suspend dance so tests can assert the panel pushed
// status=suspended via ApplyChange BEFORE issuing
// RestoreBackupPaths.
type fakeRestoreAgent struct {
	listCalls   atomic.Int64
	browseCalls atomic.Int64
	// applyAtRestoreEntry captures applyCalls at the moment the
	// restore RPC entered. >0 means apply ran before restore in
	// program order — the assertion test_overwrite cares about.
	restoreCalls        atomic.Int64
	applyCalls          atomic.Int64
	applyStatus         string
	applyUsername       string
	applyErr            error
	restoreReq          *agentv1.RestoreBackupPathsRequest
	browseReq           *agentv1.BrowseBackupSnapshotRequest
	listReq             *agentv1.ListBackupSnapshotsRequest
	applyAtRestoreEntry int64
	jobID               string
	listResp            *agentv1.ListBackupSnapshotsResponse
	browseResp          *agentv1.BrowseBackupSnapshotResponse
	restoreErr          error
}

func newFakeRestoreAgent() *fakeRestoreAgent {
	return &fakeRestoreAgent{
		jobID: "job-fake-1",
		listResp: &agentv1.ListBackupSnapshotsResponse{
			Snapshots: []*agentv1.BackupSnapshot{{Id: "snap-1"}},
		},
		browseResp: &agentv1.BrowseBackupSnapshotResponse{
			Entries: []*agentv1.BackupEntry{{Path: "/Maildir", IsDir: true}},
		},
	}
}

func (f *fakeRestoreAgent) list(_ context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
	f.listCalls.Add(1)
	f.listReq = req
	return f.listResp, nil
}

func (f *fakeRestoreAgent) browse(_ context.Context, req *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
	f.browseCalls.Add(1)
	f.browseReq = req
	return f.browseResp, nil
}

func (f *fakeRestoreAgent) restore(_ context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
	// Snapshot the apply count BEFORE incrementing restoreCalls so
	// the OverwriteSuspendsBefore test can assert apply (the
	// suspend dance) ran first.
	f.applyAtRestoreEntry = f.applyCalls.Load()
	f.restoreCalls.Add(1)
	f.restoreReq = req
	if f.restoreErr != nil {
		return nil, f.restoreErr
	}
	return &agentv1.RestoreBackupPathsResponse{JobId: f.jobID}, nil
}

func (f *fakeRestoreAgent) apply(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if req.GetTenant() != nil {
		f.applyStatus = req.GetTenant().Status
		f.applyUsername = req.GetTenant().Username
	}
	f.applyCalls.Add(1)
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

// stubAccountLookup gives the restore service the account row +
// node row it needs without touching Postgres.
type stubAccountLookup struct {
	account *models.Account
	node    *models.Node
	user    *models.User
	err     error
}

func (s *stubAccountLookup) Account(_ context.Context, _ uuid.UUID) (*models.Account, *models.Node, *models.User, error) {
	return s.account, s.node, s.user, s.err
}

type spyAccountSuspend struct {
	calls atomic.Int64
}

func (s *spyAccountSuspend) suspend(_ context.Context, _ uuid.UUID) error {
	s.calls.Add(1)
	return nil
}

func newRestoreSvcTestFixture(t *testing.T) (*service.RestoreService, *fakeRestoreAgent, uuid.UUID) {
	t.Helper()
	svc, agent, accountID, _ := newRestoreSvcTestFixtureWithSpy(t, models.StatusActive)
	return svc, agent, accountID
}

func newRestoreSvcTestFixtureWithSpy(t *testing.T, status string) (*service.RestoreService, *fakeRestoreAgent, uuid.UUID, *spyAccountSuspend) {
	t.Helper()
	agent := newFakeRestoreAgent()
	accountID := uuid.New()
	nodeID := uuid.New()
	stub := &stubAccountLookup{
		account: &models.Account{ID: accountID, NodeID: &nodeID, Status: status},
		node:    &models.Node{ID: nodeID, AgentURL: "bufnet://agent"},
		user:    &models.User{ID: uuid.New(), Username: "alice"},
	}
	spy := &spyAccountSuspend{}
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Logger:        quietLogger(),
		Accounts:      stub,
		List:          agent.list,
		Browse:        agent.browse,
		Restore:       agent.restore,
		Apply:         agent.apply,
		SuspendDB:     spy.suspend,
		ConvergeAfter: 0,
	})
	return svc, agent, accountID, spy
}

func TestRestoreService_ListSnapshots_PassesThroughToAgent(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	resp, err := svc.ListSnapshots(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, int64(1), agent.listCalls.Load(), "agent ListBackupSnapshots called once")
	assert.Equal(t, accountID.String(), agent.listReq.GetTenantId())
	require.Len(t, resp.Snapshots, 1)
	assert.Equal(t, "snap-1", resp.Snapshots[0].Id)
}

func TestRestoreService_Browse_RejectsPathTraversalAtPanelBoundary(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	for _, bad := range []string{
		"/Maildir/../etc",
		"../../etc/passwd",
		"/Maildir/cur/..",
		"/Maildir\x00",
		"/Maildir/\\evil",
		"/Maildir/*",
		"relative/path",
	} {
		t.Run(bad, func(t *testing.T) {
			_, err := svc.Browse(t.Context(), accountID, "snap-1", bad)
			require.Error(t, err, "panel must reject %q before dialling the agent", bad)
			assert.ErrorIs(t, err, service.ErrInvalidRestorePath)
		})
	}
	assert.Equal(t, int64(0), agent.browseCalls.Load(),
		"agent BrowseBackupSnapshot must NOT be called when the panel boundary rejects the path")
}

func TestRestoreService_Browse_HappyPathReachesAgent(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	resp, err := svc.Browse(t.Context(), accountID, "snap-1", "/Maildir/cur")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, int64(1), agent.browseCalls.Load())
	assert.Equal(t, "/Maildir/cur", agent.browseReq.GetPath())
	assert.Equal(t, "snap-1", agent.browseReq.GetSnapshotId())
	assert.Equal(t, accountID.String(), agent.browseReq.GetTenantId())
}

func TestRestoreService_Restore_StagingDoesNotSuspendAndCallsAgentImmediately(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	res, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/Maildir/cur/foo.eml"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
	})
	require.NoError(t, err)
	assert.Equal(t, "job-fake-1", res.JobID)
	assert.Equal(t, int64(0), agent.applyCalls.Load(),
		"staging restore MUST NOT push tenant status changes")
	assert.Equal(t, int64(1), agent.restoreCalls.Load(),
		"staging restore calls the agent directly")
	assert.Equal(t, agentv1.RestoreMode_RESTORE_MODE_STAGING, agent.restoreReq.GetMode())
}

func TestRestoreService_Restore_OverwriteSuspendsBeforeCallingAgent(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	res, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/home/u/site/wp-content"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.NoError(t, err)
	assert.Equal(t, "job-fake-1", res.JobID)

	// The order matters: apply (suspend) must happen BEFORE the
	// restore RPC, otherwise the agent's nginx + php-fpm see a
	// half-restored docroot.
	require.Equal(t, int64(1), agent.applyCalls.Load(),
		"overwrite restore must push exactly one apply (suspend)")
	require.Equal(t, int64(1), agent.restoreCalls.Load())
	assert.Equal(t, models.StatusSuspended, agent.applyStatus)
	assert.Equal(t, "alice", agent.applyUsername,
		"status UPDATE must carry the panel username so agent UPDATE upsert recovery does not create an empty-username tenant")
	assert.GreaterOrEqual(t, agent.applyAtRestoreEntry, int64(1),
		"apply (suspend) must complete BEFORE the destructive restore RPC is invoked")
	assert.Equal(t, agentv1.RestoreMode_RESTORE_MODE_OVERWRITE, agent.restoreReq.GetMode())
	// Overwrite restore returns true so the SPA can warn the
	// operator they need to explicitly resume.
	assert.True(t, res.TenantSuspended)
}

func TestRestoreService_Restore_OverwriteFlipsPanelDBBeforePushingAgent(t *testing.T) {
	svc, agent, accountID, spy := newRestoreSvcTestFixtureWithSpy(t, models.StatusActive)

	_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/home/u/site/wp-content"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), spy.calls.Load(),
		"overwrite must flip the panel DB row to suspended (otherwise the DB drifts from the agent)")
	assert.Equal(t, int64(1), agent.applyCalls.Load())
	assert.Equal(t, int64(1), agent.restoreCalls.Load())
}

func TestRestoreService_Restore_OverwriteOnAlreadySuspendedTenantSkipsSuspendDance(t *testing.T) {
	svc, agent, accountID, spy := newRestoreSvcTestFixtureWithSpy(t, models.StatusSuspended)

	res, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/Maildir/cur/foo.eml"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.NoError(t, err)
	assert.Equal(t, "job-fake-1", res.JobID)
	assert.Equal(t, int64(0), agent.applyCalls.Load(),
		"already-suspended tenant must short-circuit suspend dance for idempotency")
	assert.Equal(t, int64(0), spy.calls.Load(),
		"already-suspended tenant must NOT re-flip the panel DB row")
	assert.Equal(t, int64(1), agent.restoreCalls.Load())
	// Even though we skipped the apply, the tenant is suspended —
	// the resume responsibility still belongs to the operator.
	assert.False(t, res.TenantSuspended,
		"TenantSuspended is the action the restore performed, not the resulting tenant state")
}

func TestRestoreService_Restore_OverwriteAbortsWhenConvergeWaitFails(t *testing.T) {
	agent := newFakeRestoreAgent()
	agent.applyErr = errors.New("agent unreachable")
	accountID := uuid.New()
	nodeID := uuid.New()
	stub := &stubAccountLookup{
		account: &models.Account{ID: accountID, NodeID: &nodeID, Status: models.StatusActive},
		node:    &models.Node{ID: nodeID, AgentURL: "bufnet://agent"},
		user:    &models.User{ID: uuid.New(), Username: "alice"},
	}
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Logger:   quietLogger(),
		Accounts: stub,
		List:     agent.list,
		Browse:   agent.browse,
		Restore:  agent.restore,
		Apply:    agent.apply,
	})

	_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/home/u/site/wp-content"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent unreachable")
	assert.Equal(t, int64(0), agent.restoreCalls.Load(),
		"failed converge MUST short-circuit before the destructive restore RPC")
}

func TestRestoreService_Restore_RejectsMissingPathsAndUnspecifiedMode(t *testing.T) {
	svc, _, accountID := newRestoreSvcTestFixture(t)

	for name, req := range map[string]service.RestorePathsRequest{
		"no paths": {
			SnapshotID:  "snap-1",
			Paths:       nil,
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		},
		"empty snapshot id": {
			SnapshotID:  "",
			Paths:       []string{"/Maildir/cur"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		},
		"unspecified mode": {
			SnapshotID:  "snap-1",
			Paths:       []string{"/Maildir/cur"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_UNSPECIFIED,
		},
		"unspecified kind": {
			SnapshotID:  "snap-1",
			Paths:       []string{"/Maildir/cur"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_UNSPECIFIED,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		},
		"path with traversal": {
			SnapshotID:  "snap-1",
			Paths:       []string{"/Maildir/../etc/passwd"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.Restore(t.Context(), accountID, req)
			require.Error(t, err)
		})
	}
}

func TestRestoreService_Browse_RejectsUnsafeSnapshotIDAtPanelBoundary(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	for _, bad := range []string{
		"../snap",
		"snapshot/child",
		"snapshot\\child",
		"bad id",
		"bad*id",
	} {
		t.Run(bad, func(t *testing.T) {
			_, err := svc.Browse(t.Context(), accountID, bad, "/Maildir")
			require.Error(t, err)
			assert.ErrorIs(t, err, service.ErrInvalidRestorePath)
		})
	}
	assert.Equal(t, int64(0), agent.browseCalls.Load(),
		"agent BrowseBackupSnapshot must NOT be called when the panel boundary rejects snapshot_id")
}

func TestRestoreService_Restore_RejectsUnsafeSnapshotIDAndTooManyPathsBeforeAgent(t *testing.T) {
	svc, agent, accountID := newRestoreSvcTestFixture(t)

	_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "../snap",
		Paths:       []string{"/Maildir/cur"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, service.ErrInvalidRestorePath)

	paths := make([]string, 257)
	for i := range paths {
		paths[i] = "/Maildir/cur/msg"
	}
	_, err = svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       paths,
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, service.ErrInvalidRestorePath)
	assert.Equal(t, int64(0), agent.restoreCalls.Load(),
		"agent RestoreBackupPaths must NOT be called when panel-side restore selection validation fails")
}

func TestRestoreService_Restore_OverwriteRequiresAccountLookupInsteadOfPanicking(t *testing.T) {
	agent := newFakeRestoreAgent()
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Logger:  quietLogger(),
		Restore: agent.restore,
	})

	_, err := svc.Restore(t.Context(), uuid.New(), service.RestorePathsRequest{
		SnapshotID:  "snap-1",
		Paths:       []string{"/Maildir/cur/foo.eml"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		Mode:        agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, service.ErrRestoreServiceMisconfigured)
	assert.Equal(t, int64(0), agent.restoreCalls.Load())
}

func TestRestoreService_AppliesTenantMutex_SerializesConcurrentRestores(t *testing.T) {
	// Build a tenant whose restore takes long enough to observe
	// the second call waiting. The first restore blocks inside the
	// restore RPC until the test releases it; the second restore
	// must wait for the per-tenant mutex.
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	agent := newFakeRestoreAgent()
	wrappedRestore := func(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
		started <- struct{}{}
		<-release
		return agent.restore(ctx, req)
	}
	accountID := uuid.New()
	nodeID := uuid.New()
	stub := &stubAccountLookup{
		account: &models.Account{ID: accountID, NodeID: &nodeID, Status: models.StatusSuspended},
		node:    &models.Node{ID: nodeID, AgentURL: "bufnet://agent"},
		user:    &models.User{ID: uuid.New(), Username: "alice"},
	}
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Logger:   quietLogger(),
		Accounts: stub,
		List:     agent.list,
		Browse:   agent.browse,
		Restore:  wrappedRestore,
		Apply:    agent.apply,
	})

	doneFirst := make(chan error, 1)
	doneSecond := make(chan error, 1)
	go func() {
		_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
			SnapshotID:  "snap-1",
			Paths:       []string{"/Maildir/cur/a.eml"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		})
		doneFirst <- err
	}()
	<-started
	go func() {
		_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
			SnapshotID:  "snap-1",
			Paths:       []string{"/Maildir/cur/b.eml"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
			Mode:        agentv1.RestoreMode_RESTORE_MODE_STAGING,
		})
		doneSecond <- err
	}()

	// While the first is blocked inside Restore, the second must
	// NOT have started yet — the per-tenant mutex serialises.
	select {
	case <-started:
		t.Fatal("second restore started while first held the per-tenant mutex")
	case <-time.After(50 * time.Millisecond):
		// good — second is still waiting on the mutex
	}
	close(release)
	// drain the second start marker
	<-started

	require.NoError(t, <-doneFirst)
	require.NoError(t, <-doneSecond)
}

func TestOverwriteRestoreClaimsBandwidthSuspension(t *testing.T) {
	for _, suspendErr := range []error{nil, errors.New("cannot claim suspension")} {
		t.Run(fmt.Sprint(suspendErr), func(t *testing.T) {
			agent := newFakeRestoreAgent()
			accountID, nodeID := uuid.New(), uuid.New()
			account := &models.Account{ID: accountID, NodeID: &nodeID,
				Status: models.StatusSuspended, SuspensionReason: models.SuspensionReasonBandwidth}
			claimed := false
			svc := service.NewRestoreService(service.RestoreServiceConfig{
				Logger:   quietLogger(),
				Accounts: &stubAccountLookup{account: account, node: &models.Node{ID: nodeID}, user: &models.User{Username: "alice"}},
				SuspendDB: func(context.Context, uuid.UUID) error {
					claimed = true
					return suspendErr
				},
				Apply: agent.apply,
				Restore: func(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
					require.True(t, claimed, "claim suspension before any destructive restore")
					return agent.restore(ctx, req)
				},
			})
			_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
				SnapshotID: "snap-1", Paths: []string{"/Maildir/cur/mail.eml"},
				RestoreKind: agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER, Mode: agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
			})
			require.True(t, claimed)
			if suspendErr != nil {
				require.ErrorIs(t, err, suspendErr)
				require.Zero(t, agent.restoreCalls.Load())
			} else {
				require.NoError(t, err)
				require.Equal(t, int64(1), agent.restoreCalls.Load())
			}
		})
	}
}
