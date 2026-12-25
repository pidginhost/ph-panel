package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func TestBackupSetupBoundsAgentCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	node := seedAdminBackupLifecycleNode(t, db)
	t.Cleanup(func() {
		_, err := db.Exec("DELETE FROM nodes WHERE id=$1", node)
		assert.NoError(t, err)
	})
	health := repo.NewNodeHealthRepo(db)
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: node}))
	pusher := service.NewApplyChangePusher(db, nil, nil)
	h := &Handler{applyPusher: pusher, nodeHealth: health, config: &config.Config{HeartbeatStaleAfter: time.Minute}}
	router := chi.NewRouter()
	router.Post("/nodes/{id}/backup-config/init", h.InitNodeBackupRepo)

	for _, tc := range []struct {
		name  string
		limit time.Duration
	}{
		{"settings", service.DefaultRetryPolicy().PerCallTimeout},
		{"init", service.RestoreJobTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deadline time.Time
			pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
				record := grpc.WithUnaryInterceptor(func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
					deadline, _ = ctx.Deadline()
					return context.DeadlineExceeded
				})
				return agentclient.Dial("localhost:9090", agentclient.DialOptions{Insecure: true, Extra: []grpc.DialOption{record}})
			})
			start := time.Now()
			if tc.name == "settings" {
				require.ErrorIs(t, h.pushBackupConfig(t.Context(), node, &models.BackupConfig{}), context.DeadlineExceeded)
			} else {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/nodes/"+node.String()+"/backup-config/init", nil))
				require.Equal(t, http.StatusBadGateway, rec.Code)
			}
			require.False(t, deadline.IsZero())
			require.False(t, deadline.Before(start.Add(tc.limit)))
			require.False(t, deadline.After(time.Now().Add(tc.limit)))
		})
	}
}

func TestPutNodeBackupConfigRejectsRekeyBeforeAgentPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID := seedAdminBackupLifecycleNode(t, db)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)
		assert.NoError(t, err)
	})
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	keyring, err := crypto.NewKeyring(hex.EncodeToString(key), "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	initial := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/backups"}
	require.NoError(t, configs.Upsert(t.Context(), initial))
	require.NoError(t, repo.NewBackupRepo(db).QueueForget(t.Context(), nodeID, uuid.New(), "snap-queued"))
	health := repo.NewNodeHealthRepo(db)
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: nodeID}))
	pusher := service.NewApplyChangePusher(db, nil, nil)
	dialed := false
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		dialed = true
		return nil, assert.AnError
	})
	h := &Handler{backupConfigs: configs, applyPusher: pusher, nodeHealth: health,
		config: &config.Config{HeartbeatStaleAfter: time.Minute}}
	router := chi.NewRouter()
	router.Put("/nodes/{id}/backup-config", h.PutNodeBackupConfig)
	for _, change := range []string{"passphrase", "repository URL", "empty repository URL"} {
		t.Run(change, func(t *testing.T) {
			payload := backupConfigPayload{Enabled: true, RepoURL: initial.RepoURL}
			switch change {
			case "passphrase":
				payload.RepoPassphrase = uuid.NewString()
			case "repository URL":
				payload.RepoURL = "s3:example.test/other"
			case "empty repository URL":
				payload.RepoURL = ""
			}
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPut, "/nodes/"+nodeID.String()+"/backup-config", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusConflict, rec.Code)
			assert.Contains(t, rec.Body.String(), "backup_repo_has_snapshots")
			assert.NotContains(t, rec.Body.String(), initial.RepoPassphrase)
			if payload.RepoPassphrase != "" {
				assert.NotContains(t, rec.Body.String(), payload.RepoPassphrase)
			}
			assert.False(t, dialed, "a refused config must not reach the agent")
			got, err := configs.Get(t.Context(), nodeID)
			require.NoError(t, err)
			assert.Equal(t, initial.RepoURL, got.RepoURL)
			assert.Equal(t, initial.RepoPassphrase, got.RepoPassphrase)
		})
	}
}
