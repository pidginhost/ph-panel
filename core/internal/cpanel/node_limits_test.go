package cpanel

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// hungNode accepts every call and answers none. With roomy set it still
// answers the staging status, so a job gets as far as the fetch.
type hungNode struct {
	agentv1.MigrationServiceClient
	roomy bool
}

func hang[T any](ctx context.Context) (T, error) {
	var none T
	<-ctx.Done()
	return none, status.FromContextError(ctx.Err()).Err()
}

func (h *hungNode) GetStagingStatus(ctx context.Context, _ *agentv1.GetStagingStatusRequest, _ ...grpc.CallOption) (*agentv1.GetStagingStatusResponse, error) {
	if h.roomy {
		return &agentv1.GetStagingStatusResponse{FreeBytes: 1 << 40}, nil
	}
	return hang[*agentv1.GetStagingStatusResponse](ctx)
}

func (h *hungNode) StageArchive(ctx context.Context, _ *agentv1.StageArchiveRequest, _ ...grpc.CallOption) (*agentv1.StageArchiveResponse, error) {
	return hang[*agentv1.StageArchiveResponse](ctx)
}

func (h *hungNode) ExtractMetadata(ctx context.Context, _ *agentv1.ExtractMetadataRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentv1.MetadataChunk], error) {
	return &hungStream[agentv1.MetadataChunk]{ctx: ctx}, nil
}

func (h *hungNode) ApplyData(ctx context.Context, _ *agentv1.ApplyDataRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentv1.ApplyProgress], error) {
	return &hungStream[agentv1.ApplyProgress]{ctx: ctx}, nil
}

func (h *hungNode) DiscardStaging(context.Context, *agentv1.DiscardStagingRequest, ...grpc.CallOption) (*agentv1.DiscardStagingResponse, error) {
	return &agentv1.DiscardStagingResponse{Success: true}, nil
}

type hungStream[T any] struct {
	grpc.ClientStream
	ctx context.Context
}

func (s *hungStream[T]) Recv() (*T, error) { return hang[*T](s.ctx) }

type stalledTransfer struct {
	hungNode
	stallUpload bool
}

func (s stalledTransfer) UploadArchive(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse], error) {
	if s.stallUpload {
		return hang[*uploadStream](ctx)
	}
	time.Sleep(nodeWorkTimeout / 2)
	return &uploadStream{}, nil
}

func TestTransferArchiveBoundsEachNodeCall(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stallUpload bool
		elapsed     time.Duration
	}{
		{"upload", true, nodeWorkTimeout},
		{"apply after slow upload", false, nodeWorkTimeout + nodeWorkTimeout/2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*nodeWorkTimeout)
				defer cancel()
				start := time.Now()
				_, err := TransferArchive(ctx, &stalledTransfer{stallUpload: tc.stallUpload}, TransferRequest{
					TenantID: "tenant", Archive: strings.NewReader("data"), Size: 4, Plan: &MigrationPlan{},
				})
				require.ErrorContains(t, err, "did not finish")
				require.Equal(t, tc.elapsed, time.Since(start))
				require.NoError(t, ctx.Err())
			})
		})
	}
}

// One runner works through every import, so a node that never answers must give
// the job back. A quick question is asked again later; work that used up its
// whole limit fails the job, because repeating it would take as long again.
func TestAHungNodeReleasesTheRunner(t *testing.T) {
	call, work := nodeCallTimeout, nodeWorkTimeout
	nodeCallTimeout, nodeWorkTimeout = 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { nodeCallTimeout, nodeWorkTimeout = call, work })

	for name, tc := range map[string]struct {
		phase string
		roomy bool
		fails bool
	}{
		"staging status": {phase: models.CpanelMigrationPhaseStaging},
		"fetch":          {phase: models.CpanelMigrationPhaseStaging, roomy: true, fails: true},
		"metadata":       {phase: models.CpanelMigrationPhaseParsing, fails: true},
		"tenant probe":   {phase: models.CpanelMigrationPhaseApplying},
		"apply":          {phase: models.CpanelMigrationPhaseTransferring, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			job := nodeJob(tc.phase)
			job.SourceTokenEnc = sealedToken(t)
			job.SourceState.ArchiveName = "backup.tar.gz"
			job.PlanJSON = []byte(`{}`)
			if tc.phase != models.CpanelMigrationPhaseStaging {
				tenant := TenantIDForJob(job.ID)
				job.AccountID = &tenant
			}
			svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t),
				Agent:    agentFor(&hungNode{roomy: tc.roomy}),
				Source:   func(models.CpanelMigration, string) (SourceClient, error) { return &fakeSource{probe: okProbe()}, nil },
				Importer: &Importer{},
				Tenants: func(ctx context.Context, _, _ uuid.UUID) (bool, error) {
					return hang[bool](ctx)
				},
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.Error(t, svc.RunPhase(ctx, job))
			require.NoError(t, ctx.Err(), "the call must end on its own limit")
			if tc.fails {
				require.Contains(t, store.failed, "did not finish")
			} else {
				require.Empty(t, store.failed)
			}
		})
	}
}

// Model a deadline whose timer callback has not run yet.
type delayedTimer struct {
	context.Context
	deadline time.Time
}

func (c delayedTimer) Deadline() (time.Time, bool) { return c.deadline, true }

func TestNodeWorkDeadlineBeforeTimerCallback(t *testing.T) {
	cause := status.Error(codes.DeadlineExceeded, "deadline")
	call := delayedTimer{t.Context(), time.Now().Add(time.Hour)}
	require.ErrorIs(t, nodeWorkError(t.Context(), call, cause), cause)
	call.deadline = time.Now().Add(-time.Second)
	require.True(t, classifyAgentError(nodeWorkError(t.Context(), call, cause)).Fatal)
}

// A run stopped by the panel keeps its own cause.
func TestNodeWorkErrorOnlyRenamesItsOwnLimit(t *testing.T) {
	parent, stop := context.WithCancel(t.Context())
	callCtx, cancel := context.WithTimeout(parent, 0)
	defer cancel()
	<-callCtx.Done()
	cause := status.Error(codes.DeadlineExceeded, "deadline")
	require.Equal(t, codes.Unknown, status.Code(nodeWorkError(parent, callCtx, cause)))
	require.NoError(t, nodeWorkError(parent, callCtx, nil))
	stop()
	require.True(t, errors.Is(nodeWorkError(parent, callCtx, cause), cause))
}
