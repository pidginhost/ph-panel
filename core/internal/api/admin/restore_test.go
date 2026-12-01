package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// stubRestoreAccountLookup feeds the service a synthetic account
// without touching Postgres, mirroring the pattern used elsewhere
// in admin_test.go for hermetic unit tests.
type stubRestoreAccountLookup struct {
	account *models.Account
	node    *models.Node
	user    *models.User
	err     error
}

func (s *stubRestoreAccountLookup) Account(_ context.Context, _ uuid.UUID) (*models.Account, *models.Node, *models.User, error) {
	return s.account, s.node, s.user, s.err
}

func newRestoreHandlerFixture(t *testing.T) (*Handler, uuid.UUID, *atomic.Int64, *agentv1.RestoreBackupPathsRequest) {
	t.Helper()

	accountID := uuid.New()
	nodeID := uuid.New()
	stub := &stubRestoreAccountLookup{
		account: &models.Account{ID: accountID, NodeID: &nodeID, Status: models.StatusActive},
		node:    &models.Node{ID: nodeID, AgentURL: "bufnet://agent"},
		user:    &models.User{ID: uuid.New(), Username: "alice"},
	}
	restoreCalls := atomic.Int64{}
	var capturedRestore *agentv1.RestoreBackupPathsRequest
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Logger:   slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})),
		Accounts: stub,
		List: func(_ context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
			return &agentv1.ListBackupSnapshotsResponse{
				Snapshots: []*agentv1.BackupSnapshot{{Id: "snap-1", Host: "node1.test", Tags: []string{"tenant=" + req.GetTenantId()}}},
			}, nil
		},
		Browse: func(_ context.Context, _ *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
			return &agentv1.BrowseBackupSnapshotResponse{
				Entries: []*agentv1.BackupEntry{{Path: "/Maildir", IsDir: true}},
			}, nil
		},
		Restore: func(_ context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
			restoreCalls.Add(1)
			capturedRestore = req
			return &agentv1.RestoreBackupPathsResponse{JobId: "job-42"}, nil
		},
		Apply: func(_ context.Context, _ *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
			return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
		},
	})
	h := &Handler{restoreSvc: svc}
	return h, accountID, &restoreCalls, capturedRestore
}

func routerWithRestore(h *Handler) *chi.Mux {
	r := chi.NewRouter()
	r.Get("/tenants/{id}/backups/snapshots", h.ListRestoreSnapshots)
	r.Get("/tenants/{id}/backups/snapshots/{snapshot_id}", h.BrowseRestoreSnapshot)
	r.Post("/tenants/{id}/backups/restore", h.RestoreBackupPaths)
	return r
}

func TestListRestoreSnapshots_HappyPathReturns200(t *testing.T) {
	h, accountID, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodGet, "/tenants/"+accountID.String()+"/backups/snapshots", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body struct {
		Data struct {
			Snapshots []struct {
				ID string `json:"id"`
			} `json:"snapshots"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	require.Len(t, body.Data.Snapshots, 1)
	assert.Equal(t, "snap-1", body.Data.Snapshots[0].ID)
}

func TestListRestoreSnapshots_InvalidAccountID400(t *testing.T) {
	h, _, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodGet, "/tenants/not-a-uuid/backups/snapshots", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestBrowseRestoreSnapshot_HappyPathReturns200(t *testing.T) {
	h, accountID, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodGet, "/tenants/"+accountID.String()+"/backups/snapshots/snap-1?path=/Maildir", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body struct {
		Data struct {
			Entries []struct {
				Path  string `json:"path"`
				IsDir bool   `json:"is_dir"`
			} `json:"entries"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	require.Len(t, body.Data.Entries, 1)
	assert.Equal(t, "/Maildir", body.Data.Entries[0].Path)
}

func TestBrowseRestoreSnapshot_TraversalReturns400(t *testing.T) {
	h, accountID, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodGet,
		"/tenants/"+accountID.String()+"/backups/snapshots/snap-1?path=/Maildir/../etc",
		nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

func TestBrowseRestoreSnapshot_UnsafeSnapshotIDReturns400(t *testing.T) {
	h, accountID, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodGet,
		"/tenants/"+accountID.String()+"/backups/snapshots/bad%20id?path=/Maildir",
		nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

func TestRestoreBackupPaths_HappyPathStaging200(t *testing.T) {
	h, accountID, restoreCalls, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	body := `{
		"snapshot_id": "snap-1",
		"paths": ["/Maildir/cur/foo.eml"],
		"restore_kind": "RESTORE_KIND_MAILDIR_FOLDER",
		"mode": "RESTORE_MODE_STAGING"
	}`
	req := httptest.NewRequest(http.MethodPost,
		"/tenants/"+accountID.String()+"/backups/restore",
		bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp struct {
		Data struct {
			JobID           string `json:"job_id"`
			TenantSuspended bool   `json:"tenant_suspended"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, "job-42", resp.Data.JobID)
	assert.False(t, resp.Data.TenantSuspended)
	assert.Equal(t, int64(1), restoreCalls.Load())
}

func TestRestoreBackupPaths_MalformedBody400(t *testing.T) {
	h, accountID, _, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	req := httptest.NewRequest(http.MethodPost,
		"/tenants/"+accountID.String()+"/backups/restore",
		bytes.NewBufferString("{not json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestRestoreBackupPaths_RejectsUnspecifiedMode400(t *testing.T) {
	h, accountID, restoreCalls, _ := newRestoreHandlerFixture(t)
	router := routerWithRestore(h)

	body := `{
		"snapshot_id": "snap-1",
		"paths": ["/Maildir/cur/foo.eml"],
		"restore_kind": "RESTORE_KIND_MAILDIR_FOLDER",
		"mode": "RESTORE_MODE_UNSPECIFIED"
	}`
	req := httptest.NewRequest(http.MethodPost,
		"/tenants/"+accountID.String()+"/backups/restore",
		bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, int64(0), restoreCalls.Load(),
		"agent restore RPC must NOT be called when the mode is invalid")
}

func TestRestoreBackupPaths_ServiceErrorReturns502(t *testing.T) {
	// Build a handler whose restore seam returns a hard error.
	accountID := uuid.New()
	nodeID := uuid.New()
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		Accounts: &stubRestoreAccountLookup{
			account: &models.Account{ID: accountID, NodeID: &nodeID, Status: models.StatusSuspended},
			node:    &models.Node{ID: nodeID, AgentURL: "bufnet://agent"},
			user:    &models.User{ID: uuid.New(), Username: "alice"},
		},
		List: func(context.Context, *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
			return nil, nil
		},
		Browse: func(context.Context, *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
			return nil, nil
		},
		Restore: func(context.Context, *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
			return nil, errors.New("agent restic unreachable")
		},
		Apply: func(context.Context, *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
			return &agentv1.ChangeResult{Success: true}, nil
		},
	})
	h := &Handler{restoreSvc: svc}
	router := routerWithRestore(h)

	body := `{
		"snapshot_id": "snap-1",
		"paths": ["/Maildir/cur/foo.eml"],
		"restore_kind": "RESTORE_KIND_MAILDIR_FOLDER",
		"mode": "RESTORE_MODE_STAGING"
	}`
	req := httptest.NewRequest(http.MethodPost,
		"/tenants/"+accountID.String()+"/backups/restore",
		bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code, "body: %s", rec.Body.String())
}

func TestRestoreEndpoints_ServiceUnavailableWhenNotWired(t *testing.T) {
	h := &Handler{} // no restoreSvc
	router := routerWithRestore(h)

	accountID := uuid.New().String()
	for _, c := range []struct {
		name string
		req  *http.Request
	}{
		{"list", httptest.NewRequest(http.MethodGet, "/tenants/"+accountID+"/backups/snapshots", nil)},
		{"browse", httptest.NewRequest(http.MethodGet, "/tenants/"+accountID+"/backups/snapshots/snap-1?path=/Maildir", nil)},
		{"restore", httptest.NewRequest(http.MethodPost, "/tenants/"+accountID+"/backups/restore", bytes.NewBufferString(`{"snapshot_id":"snap-1","paths":["/x"],"restore_kind":"RESTORE_KIND_MAILDIR_FOLDER","mode":"RESTORE_MODE_STAGING"}`))},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, c.req)
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		})
	}
}
