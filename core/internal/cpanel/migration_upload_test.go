package cpanel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

// uploadingAgent records what the panel forwarded, and models the node's own
// accounting: a slot's size is the highest offset written, so a repeated range
// leaves it unchanged.
type uploadingAgent struct {
	agentv1.MigrationServiceClient
	slotID    string
	staged    []byte
	requests  []*agentv1.UploadArchiveRequest
	openErr   error
	sendErr   error
	uploadCtx context.Context
}

func (a *uploadingAgent) GetStagingStatus(_ context.Context, req *agentv1.GetStagingStatusRequest, _ ...grpc.CallOption) (*agentv1.GetStagingStatusResponse, error) {
	if req.GetStagingId() == "" || req.GetStagingId() != a.slotID {
		return &agentv1.GetStagingStatusResponse{FreeBytes: 1 << 30}, nil
	}
	return &agentv1.GetStagingStatusResponse{
		ArchivePresent: true,
		ArchiveBytes:   uint64(len(a.staged)),
		FreeBytes:      1 << 30,
	}, nil
}

func (a *uploadingAgent) UploadArchive(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse], error) {
	a.uploadCtx = ctx
	if a.openErr != nil {
		return nil, a.openErr
	}
	return &uploadingStream{agent: a}, nil
}

type uploadingStream struct {
	grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse]
	agent *uploadingAgent
}

func (s *uploadingStream) Send(req *agentv1.UploadArchiveRequest) error {
	if s.agent.sendErr != nil {
		return s.agent.sendErr
	}
	s.agent.requests = append(s.agent.requests, req)
	end := int(req.GetOffset()) + len(req.GetData())
	if end > len(s.agent.staged) {
		grown := make([]byte, end)
		copy(grown, s.agent.staged)
		s.agent.staged = grown
	}
	copy(s.agent.staged[req.GetOffset():], req.GetData())
	return nil
}

func (s *uploadingStream) CloseAndRecv() (*agentv1.UploadArchiveResponse, error) {
	if s.agent.slotID == "" {
		s.agent.slotID = "slot-opened-by-upload"
	}
	return &agentv1.UploadArchiveResponse{
		StagingId:    s.agent.slotID,
		BytesWritten: uint64(len(s.agent.staged)),
	}, nil
}

func uploadJob() *models.CpanelMigration {
	nodeID := uuid.New()
	return &models.CpanelMigration{
		ID:         uuid.New(),
		SourceKind: models.CpanelMigrationSourceUpload,
		NodeID:     &nodeID,
		Status:     models.CpanelMigrationStatusRunning,
		Phase:      models.CpanelMigrationPhaseStaging,
	}
}

func uploadService(t *testing.T, agent agentv1.MigrationServiceClient, store MigrationStore) *MigrationService {
	t.Helper()
	return NewMigrationService(MigrationDeps{
		Store:   store,
		Keyring: testKeyring(t),
		Agent:   agentFor(agent),
	})
}

// TestArchiveUploadForwardsSequentialRanges is the whole point of the endpoint:
// the panel is a conduit. Each request carries one slice, the node ends up
// holding the archive, and nothing on the panel ever holds more than a chunk.
func TestArchiveUploadForwardsSequentialRanges(t *testing.T) {
	archive := []byte(strings.Repeat("cpmove", 400))
	agent := &uploadingAgent{}
	store := &fakeStore{}
	svc := uploadService(t, agent, store)
	job := uploadJob()

	half := len(archive) / 2
	staged, err := svc.UploadArchiveRange(context.Background(), job, bytes.NewReader(archive[:half]),
		ArchiveRange{Start: 0, End: int64(half), Total: int64(len(archive))})
	require.NoError(t, err)
	require.NotEmpty(t, staged)
	require.Equal(t, staged, job.StagingID, "the caller must receive the slot to persist under the upload lock")

	job.StagingID = staged
	_, err = svc.UploadArchiveRange(context.Background(), job, bytes.NewReader(archive[half:]),
		ArchiveRange{Start: int64(half), End: int64(len(archive)), Total: int64(len(archive))})
	require.NoError(t, err)

	require.Equal(t, archive, agent.staged, "the node holds exactly what was uploaded")
	for _, req := range agent.requests {
		require.LessOrEqual(t, len(req.GetData()), UploadChunkBytes,
			"a request larger than the chunk limit means the panel buffered")
		require.Equal(t, uint64(len(archive)), req.GetMaxBytes(),
			"max_bytes is the whole archive even on a later range, so the node credits back what it holds")
	}
}

// TestArchiveUploadRepeatsARangeIdempotently keeps a resumed upload from
// duplicating bytes: the browser may re-send a range whose response it never
// saw, and the node addresses writes by offset precisely so that is harmless.
func TestArchiveUploadRepeatsARangeIdempotently(t *testing.T) {
	archive := []byte(strings.Repeat("a", 2048))
	agent := &uploadingAgent{}
	svc := uploadService(t, agent, &fakeStore{})
	job := uploadJob()

	half := len(archive) / 2
	first, err := svc.UploadArchiveRange(context.Background(), job, bytes.NewReader(archive[:half]),
		ArchiveRange{Start: 0, End: int64(half), Total: int64(len(archive))})
	require.NoError(t, err)
	job.StagingID = first

	_, err = svc.UploadArchiveRange(context.Background(), job, bytes.NewReader(archive[:half]),
		ArchiveRange{Start: 0, End: int64(half), Total: int64(len(archive))})
	require.NoError(t, err)
	require.Len(t, agent.staged, half, "a repeated range must not append")
}

// TestArchiveUploadRejectsAGap stops a hole being written into the middle of
// an archive. A tarball with a gap is not a short file the node can notice; it
// is a corrupt one that fails hours later during extraction.
func TestArchiveUploadRejectsAGap(t *testing.T) {
	agent := &uploadingAgent{slotID: "slot-1", staged: make([]byte, 100)}
	svc := uploadService(t, agent, &fakeStore{})
	job := uploadJob()
	job.StagingID = "slot-1"

	_, err := svc.UploadArchiveRange(context.Background(), job, bytes.NewReader([]byte("late")),
		ArchiveRange{Start: 500, End: 504, Total: 1000})
	require.ErrorIs(t, err, ErrArchiveRangeGap)
	require.Empty(t, agent.requests, "nothing may be forwarded once the range is known to be wrong")
}

// TestArchiveUploadRefusesAFirstRangeThatDoesNotStartAtZero is the same guard
// before a slot exists: there is nothing staged, so only offset zero is valid.
func TestArchiveUploadRefusesAFirstRangeThatDoesNotStartAtZero(t *testing.T) {
	agent := &uploadingAgent{}
	svc := uploadService(t, agent, &fakeStore{})

	_, err := svc.UploadArchiveRange(context.Background(), uploadJob(), bytes.NewReader([]byte("x")),
		ArchiveRange{Start: 10, End: 11, Total: 100})
	require.ErrorIs(t, err, ErrArchiveRangeGap)
}

// TestArchiveUploadRefusesARangeOutsideTheArchive rejects a declared total the
// range cannot fit in, before any of it reaches the node.
func TestArchiveUploadRefusesARangeOutsideTheArchive(t *testing.T) {
	agent := &uploadingAgent{}
	svc := uploadService(t, agent, &fakeStore{})

	for _, bad := range []ArchiveRange{
		{Start: 0, End: 200, Total: 100},
		{Start: -1, End: 10, Total: 100},
		{Start: 10, End: 5, Total: 100},
		{Start: 0, End: 10, Total: 0},
	} {
		_, err := svc.UploadArchiveRange(context.Background(), uploadJob(), bytes.NewReader([]byte("x")), bad)
		require.Error(t, err, "range %+v must be refused", bad)
	}
}

// TestArchiveUploadRefusesAJobThatIsNotWaitingForAnArchive keeps an upload
// from landing on a remote-source job, whose archive the node fetches itself.
func TestArchiveUploadRefusesAJobThatIsNotWaitingForAnArchive(t *testing.T) {
	agent := &uploadingAgent{}
	svc := uploadService(t, agent, &fakeStore{})

	remote := uploadJob()
	remote.SourceKind = models.CpanelMigrationSourceRemote
	_, err := svc.UploadArchiveRange(context.Background(), remote, bytes.NewReader([]byte("x")),
		ArchiveRange{Start: 0, End: 1, Total: 1})
	require.ErrorIs(t, err, ErrArchiveUploadNotAccepted)

	parsed := uploadJob()
	parsed.Phase = models.CpanelMigrationPhaseParsing
	_, err = svc.UploadArchiveRange(context.Background(), parsed, bytes.NewReader([]byte("x")),
		ArchiveRange{Start: 0, End: 1, Total: 1})
	require.ErrorIs(t, err, ErrArchiveUploadNotAccepted)

	done := uploadJob()
	done.Status = models.CpanelMigrationStatusSuccess
	_, err = svc.UploadArchiveRange(context.Background(), done, bytes.NewReader([]byte("x")),
		ArchiveRange{Start: 0, End: 1, Total: 1})
	require.ErrorIs(t, err, ErrArchiveUploadNotAccepted)
}

// TestArchiveUploadReportsTheStagedOffset is what a resuming browser asks for
// after a dropped connection.
func TestArchiveUploadReportsTheStagedOffset(t *testing.T) {
	agent := &uploadingAgent{slotID: "slot-1", staged: make([]byte, 4096)}
	svc := uploadService(t, agent, &fakeStore{})
	job := uploadJob()
	job.StagingID = "slot-1"

	offset, err := svc.StagedArchiveOffset(context.Background(), job)
	require.NoError(t, err)
	require.Equal(t, int64(4096), offset)

	// A job with no slot yet has staged nothing, and asking the node about a
	// slot that does not exist would be a dial for no reason.
	fresh := uploadJob()
	offset, err = svc.StagedArchiveOffset(context.Background(), fresh)
	require.NoError(t, err)
	require.Zero(t, offset)
}

// TestArchiveUploadPropagatesAStreamFailure keeps a half-written range from
// looking like a completed one.
func TestArchiveUploadPropagatesAStreamFailure(t *testing.T) {
	agent := &uploadingAgent{sendErr: errors.New("connection reset")}
	svc := uploadService(t, agent, &fakeStore{})

	_, err := svc.UploadArchiveRange(context.Background(), uploadJob(), bytes.NewReader([]byte("payload")),
		ArchiveRange{Start: 0, End: 7, Total: 7})
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection reset")
}

var _ io.Reader = (*bytes.Reader)(nil)

func TestArchiveUploadRejectsChangedTotal(t *testing.T) {
	for _, total := range []int64{8, 12} {
		agent := &uploadingAgent{slotID: "slot-1", staged: []byte("data")}
		job := uploadJob()
		job.StagingID, job.ArchiveBytes = "slot-1", 10
		_, err := uploadService(t, agent, &fakeStore{}).UploadArchiveRange(t.Context(), job,
			strings.NewReader("next"), ArchiveRange{Start: 4, End: 8, Total: total})
		require.Error(t, err)
		require.Empty(t, agent.requests)
	}
}

func TestArchiveUploadCancelsStreamAfterReadFailure(t *testing.T) {
	agent := &uploadingAgent{}
	_, err := uploadService(t, agent, &fakeStore{}).UploadArchiveRange(t.Context(), uploadJob(),
		strings.NewReader("short"), ArchiveRange{End: 10, Total: 10})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorIs(t, agent.uploadCtx.Err(), context.Canceled)
}

func TestUploadStagingWaitsForAllBytes(t *testing.T) {
	agent := &uploadingAgent{slotID: "slot-1", staged: []byte("first")}
	job := uploadJob()
	job.StagingID, job.ArchiveBytes = "slot-1", 10
	svc := uploadService(t, agent, &fakeStore{})
	require.ErrorIs(t, svc.phaseStaging(t.Context(), job), ErrPhaseNotReady)
	agent.staged = []byte("first-last")
	require.ErrorIs(t, svc.phaseStaging(t.Context(), job), ErrPhaseNotReady)
	_, err := svc.UploadArchiveRange(t.Context(), job, strings.NewReader("-last"), ArchiveRange{Start: 5, End: 10, Total: 10})
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseParsing, job.Phase)
}

func TestUploadStagingPlacesBeforeWaiting(t *testing.T) {
	job := uploadJob()
	job.NodeID = nil
	nodeID := uuid.New()
	svc := uploadService(t, &uploadingAgent{}, &fakeStore{})
	svc.placement = func(context.Context, *uuid.UUID, []uuid.UUID) (uuid.UUID, error) { return nodeID, nil }
	svc.nodes = func(_ context.Context, id uuid.UUID) (*models.Node, error) {
		return &models.Node{ID: id, NodeType: models.NodeTypeHosting}, nil
	}
	require.ErrorIs(t, svc.phaseStaging(t.Context(), job), ErrPhaseNotReady)
	require.Equal(t, &nodeID, job.NodeID)
}
