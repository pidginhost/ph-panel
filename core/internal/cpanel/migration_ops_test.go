package cpanel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

type discardDirectory struct {
	MigrationDirectory
	deleted bool
}

func (d *discardDirectory) Delete(context.Context, uuid.UUID) error {
	d.deleted = true
	return nil
}

type forgetErrorStore struct{ fakeStore }

func (s *forgetErrorStore) ForgetStaging(context.Context, uuid.UUID, string) error {
	return errors.New("slot write failed")
}

func TestDiscardRequiresConfirmedStagingCleanup(t *testing.T) {
	for _, tc := range []struct {
		name        string
		discardErr  error
		missingNode bool
		forgetError bool
		wantDeleted bool
	}{
		{name: "released", wantDeleted: true},
		{name: "already gone", discardErr: status.Error(codes.NotFound, "gone"), wantDeleted: true},
		{name: "busy", discardErr: status.Error(codes.FailedPrecondition, "busy")},
		{name: "offline", discardErr: status.Error(codes.Unavailable, "offline")},
		{name: "old agent", discardErr: status.Error(codes.Unimplemented, "old agent")},
		{name: "wrong tenant", discardErr: status.Error(codes.PermissionDenied, "wrong tenant")},
		{name: "unknown node", missingNode: true},
		{name: "failed persistence", forgetError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := nodeJob(models.CpanelMigrationPhaseCompleted)
			job.Status = models.CpanelMigrationStatusFailed
			if tc.missingNode {
				job.NodeID = nil
			}
			directory := &discardDirectory{}
			store := &fakeStore{}
			var persistence MigrationStore = store
			if tc.forgetError {
				persistence = &forgetErrorStore{}
			}
			agent := &discardingAgent{discardErr: tc.discardErr}
			svc := NewMigrationService(MigrationDeps{Store: persistence, Directory: directory, Agent: agentFor(agent)})

			err := svc.Discard(t.Context(), job)
			if tc.wantDeleted {
				require.NoError(t, err)
				require.Equal(t, job.StagingID, store.forgotten)
			} else {
				require.Error(t, err)
				require.Empty(t, store.forgotten)
			}
			require.Equal(t, tc.wantDeleted, directory.deleted)
		})
	}
}

type cancelDirectory struct {
	MigrationDirectory
	mark func(context.Context, uuid.UUID, string) error
}

func TestStagingReleaseBoundsNetworkWork(t *testing.T) {
	for _, callerDeadline := range []time.Duration{0, time.Second} {
		t.Run(callerDeadline.String(), func(t *testing.T) {
			ctx := t.Context()
			if callerDeadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, callerDeadline)
				defer cancel()
			}
			agent := &discardingAgent{}
			svc := NewMigrationService(MigrationDeps{Agent: agentFor(agent)})
			require.NoError(t, svc.releaseStaging(ctx, nodeJob(models.CpanelMigrationPhaseCompleted)))
			deadline, ok := agent.discardCtx.Deadline()
			require.True(t, ok, "an unresponsive node must not occupy the worker indefinitely")
			require.LessOrEqual(t, time.Until(deadline), 30*time.Second)
			if callerDeadline > 0 {
				parentDeadline, _ := ctx.Deadline()
				require.Equal(t, parentDeadline, deadline, "cleanup cannot extend the caller's deadline")
			}
			require.ErrorIs(t, agent.discardCtx.Err(), context.Canceled, "the release must free its timer")
		})
	}
}

func (d cancelDirectory) MarkCanceled(ctx context.Context, id uuid.UUID, reason string) error {
	return d.mark(ctx, id, reason)
}

func TestCancelRecordsDecisionBeforeNetworkCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	job := &models.CpanelMigration{ID: uuid.New(), NodeID: new(uuid.New()), StagingID: "slot", Status: models.CpanelMigrationStatusRunning}
	marked := false
	svc := NewMigrationService(MigrationDeps{
		Directory: cancelDirectory{mark: func(ctx context.Context, id uuid.UUID, reason string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			require.Equal(t, job.ID, id)
			require.Equal(t, "stop", reason)
			marked = true
			return nil
		}},
		Agent: func(context.Context, uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
			require.True(t, marked, "a stalled agent must not leave the migration running")
			cancel()
			return nil, nil, context.Canceled
		},
	})
	require.NoError(t, svc.Cancel(ctx, job, "stop"))
	require.True(t, marked)
}

func TestCancelDoesNotCleanUpAfterLosingTerminalWrite(t *testing.T) {
	job := &models.CpanelMigration{ID: uuid.New(), NodeID: new(uuid.New()), StagingID: "slot", Status: models.CpanelMigrationStatusRunning}
	svc := NewMigrationService(MigrationDeps{
		Directory: cancelDirectory{mark: func(context.Context, uuid.UUID, string) error {
			return repo.ErrCpanelMigrationFinished
		}},
		Agent: func(context.Context, uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
			t.Error("a stale cancel must not touch a finished job's node")
			return nil, nil, context.Canceled
		},
	})
	require.ErrorIs(t, svc.Cancel(t.Context(), job, "stop"), repo.ErrCpanelMigrationFinished)
}

func TestCancelDefersSourceCleanupToTheLeaseHolder(t *testing.T) {
	job := &models.CpanelMigration{
		ID: uuid.New(), Status: models.CpanelMigrationStatusRunning,
		SourceKind: models.CpanelMigrationSourceRemote, SourceTokenEnc: sealedToken(t),
		SourceState: models.CpanelSourceState{FTPUser: "fetch-in-flight"},
	}
	marked := false
	svc := NewMigrationService(MigrationDeps{
		Keyring: testKeyring(t),
		Directory: cancelDirectory{mark: func(context.Context, uuid.UUID, string) error {
			marked = true
			return nil
		}},
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			t.Error("source cleanup must wait until the worker releases its lease")
			return nil, context.Canceled
		},
	})
	require.NoError(t, svc.Cancel(t.Context(), job, "stop"))
	require.True(t, marked)
}

func TestImportRechecksTheOperatorsNodeAllocation(t *testing.T) {
	job := &models.CpanelMigration{
		ID: uuid.New(), ResellerID: uuid.New(), NodeID: new(uuid.New()),
		PlanJSON: []byte(`{"username":"imported","main_domain":"example.test"}`),
	}
	allocationRead := false
	svc := NewMigrationService(MigrationDeps{
		Allocation: func(_ context.Context, operator uuid.UUID) ([]uuid.UUID, error) {
			require.Equal(t, job.ResellerID, operator)
			allocationRead = true
			return []uuid.UUID{uuid.New()}, nil
		},
	})
	require.ErrorContains(t, svc.importAccount(t.Context(), job), "destination node is no longer allocated to the operator")
	require.True(t, allocationRead)
	require.Nil(t, job.AccountID)
	require.Empty(t, job.CredentialsEnc)
}
