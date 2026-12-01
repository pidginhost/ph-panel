package admin_test

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/api/cpanelmig"
	"github.com/pidginhost/phpanel/core/internal/cpanel"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

type archiveHTTPAgent struct {
	agentv1.MigrationServiceClient
	data []byte
	ctx  context.Context
}

func (a *archiveHTTPAgent) GetStagingStatus(context.Context, *agentv1.GetStagingStatusRequest, ...grpc.CallOption) (*agentv1.GetStagingStatusResponse, error) {
	return &agentv1.GetStagingStatusResponse{ArchivePresent: true, ArchiveBytes: uint64(len(a.data))}, nil
}

func (a *archiveHTTPAgent) UploadArchive(ctx context.Context, _ ...grpc.CallOption) (grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse], error) {
	a.ctx = ctx
	return &archiveHTTPStream{agent: a}, nil
}

type archiveHTTPStream struct {
	grpc.ClientStreamingClient[agentv1.UploadArchiveRequest, agentv1.UploadArchiveResponse]
	agent *archiveHTTPAgent
}

func (s *archiveHTTPStream) Send(req *agentv1.UploadArchiveRequest) error {
	end := int(req.GetOffset()) + len(req.GetData())
	if end > len(s.agent.data) {
		s.agent.data = append(s.agent.data, make([]byte, end-len(s.agent.data))...)
	}
	copy(s.agent.data[req.GetOffset():], req.GetData())
	return nil
}

func (s *archiveHTTPStream) CloseAndRecv() (*agentv1.UploadArchiveResponse, error) {
	return &agentv1.UploadArchiveResponse{StagingId: "http-slot", BytesWritten: uint64(len(s.agent.data))}, nil
}

type endlessArchiveBody struct{ read int }

type archiveReaderFunc func([]byte) (int, error)

func (read archiveReaderFunc) Read(p []byte) (int, error) { return read(p) }

func (b *endlessArchiveBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	b.read += len(p)
	return len(p), nil
}

func TestCpanelMigrationArchiveStreamsBoundedRanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID, _, audit := setupTestRouterFull(t)
	nodeID := seedMigrationNode(t, db, "archive-stream-"+uuid.NewString())
	jobs := repo.NewCpanelMigrationRepo(db)
	agent := &archiveHTTPAgent{}
	svc := cpanel.NewMigrationService(cpanel.MigrationDeps{Store: jobs, Agent: func(context.Context, uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
		return agent, func() error { return nil }, nil
	}})
	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	cpanelmig.New(cpanelmig.Deps{Jobs: jobs, Service: svc, Audit: audit}).ArchiveRoutes(router)
	token := ownerToken(t, ownerID)
	jobID := seedAdminCpanelJob(t, db, ownerID, models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil)
	_, err := db.Exec(`UPDATE cpanel_migrations SET node_id=$2 WHERE id=$1`, jobID, nodeID)
	require.NoError(t, err)
	upload := func(header string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/cpanel-migrations/"+jobID.String()+"/archive", body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Range", header)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	firstBody := strings.NewReader("abcd")
	checkedConcurrent := false
	rec := upload("bytes 0-3/8", archiveReaderFunc(func(p []byte) (int, error) {
		if !checkedConcurrent {
			checkedConcurrent = true
			other := upload("bytes 0-3/12", strings.NewReader("xxxx"))
			require.Equal(t, 409, other.Code, other.Body.String())
			require.Equal(t, "archive_upload_busy", errorCodeOf(other.Body.Bytes()))
		}
		return firstBody.Read(p)
	}))
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.True(t, checkedConcurrent)
	job, err := jobs.FindByID(t.Context(), jobID)
	require.NoError(t, err)
	require.Equal(t, "http-slot", job.StagingID)
	require.Equal(t, int64(8), job.ArchiveBytes)
	require.NoError(t, svc.RunPhase(t.Context(), job))
	job, err = jobs.FindByID(t.Context(), jobID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseStaging, job.Phase)

	rec = upload("bytes 4-7/12", strings.NewReader("efgh"))
	require.Equal(t, 409, rec.Code, rec.Body.String())
	require.Equal(t, "abcd", string(agent.data))

	endless := &endlessArchiveBody{}
	rec = upload("bytes 4-7/8", endless)
	require.Equal(t, 413, rec.Code, rec.Body.String())
	require.LessOrEqual(t, endless.read, 5, "the body limit may read only one byte beyond the declared range")
	require.LessOrEqual(t, len(agent.data), 8)
	require.ErrorIs(t, agent.ctx.Err(), context.Canceled)
	require.NoError(t, svc.RunPhase(t.Context(), job))
	job, err = jobs.FindByID(t.Context(), jobID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseStaging, job.Phase, "rejected bytes must not make the job runnable")

	rec = upload("bytes 4-7/8", strings.NewReader("efgh"))
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Equal(t, "abcdefgh", string(agent.data))
	job, err = jobs.FindByID(t.Context(), jobID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseParsing, job.Phase)
	rec = upload("bytes 0-3/8", strings.NewReader("xxxx"))
	require.Equal(t, 409, rec.Code, rec.Body.String())
	require.Equal(t, "abcdefgh", string(agent.data))
}
