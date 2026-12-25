package account_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// A clone URL is immutable creation metadata. A repaired legacy remote may
// succeed or fail for unrelated reasons; an HTTPS clone can change remotes too.
func TestPullGitRepositoryDoesNotDiagnoseFromCloneHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	placeAccountOnAgentNode(t, db, accountID)
	store := repo.NewGitRepositoryRepo(db)
	token := accountToken(t, userID)

	for _, tt := range []struct {
		name     string
		cloneURL string
		message  string
		rpcErr   error
		success  bool
	}{
		{"legacy_conflict", "git://example.com/r.git", "git pull: cannot fast-forward", nil, false},
		{"legacy_transport", "GIT://example.com/r.git", "origin remote url is not allowed", nil, false},
		{"changed_https_remote", "https://example.com/r.git", "origin remote url is not allowed", nil, false},
		{"changed_local_remote", "", "origin remote url is not allowed", nil, false},
		{"legacy_unavailable", "git://example.com/r.git", "", status.Error(codes.Unavailable, "node unavailable"), false},
		{"legacy_repaired", "git://example.com/r.git", "", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := &models.GitRepository{
				AccountID: accountID, Name: tt.name, RepoPath: "repositories/" + tt.name,
				CloneURL: tt.cloneURL, DefaultBranch: "main", LastCommit: "abc1234",
			}
			require.NoError(t, store.Create(t.Context(), g))
			t.Cleanup(func() { require.NoError(t, store.Delete(context.Background(), g.ID)) })
			before, err := store.FindByID(t.Context(), g.ID)
			require.NoError(t, err)
			require.NotNil(t, before)

			calls := 0
			router := accountRouterWithInstallDialer(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
				return agentclient.Dial("example.com:443", agentclient.DialOptions{
					Insecure: true,
					Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
						calls++
						require.Equal(t, agentv1.GitService_PullRepository_FullMethodName, method)
						pull := req.(*agentv1.PullRepositoryRequest)
						assert.Equal(t, accountID.String(), pull.GetTenantId())
						assert.Equal(t, g.RepoPath, pull.GetRepoPath())
						if tt.rpcErr != nil {
							return tt.rpcErr
						}
						result := reply.(*agentv1.GitRepositoryResponse)
						result.Success, result.Message = tt.success, tt.message
						// Failed replies must never persist even partial status.
						result.Repository = &agentv1.GitRepositoryInfo{
							RepoPath: g.RepoPath, CloneUrl: "https://example.com/r.git",
							CurrentBranch: "main", LastCommit: "def5678", Exists: true,
						}
						return nil
					})},
				})
			})

			rec := doJSON(t, router, token, http.MethodPost, "/git/repositories/"+g.ID.String()+"/pull", "")
			require.Equal(t, 1, calls)
			after, err := store.FindByID(t.Context(), g.ID)
			require.NoError(t, err)
			require.NotNil(t, after, "a failed pull must not delete the repository")
			if tt.success {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Equal(t, "def5678", after.LastCommit)
				assert.Equal(t, tt.cloneURL, after.CloneURL)
				var body struct {
					Data models.GitRepository `json:"data"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assert.Equal(t, "def5678", body.Data.LastCommit)
				assert.Equal(t, tt.cloneURL, body.Data.CloneURL)
				return
			}
			wantStatus, wantCode := http.StatusUnprocessableEntity, "git_pull_failed"
			if tt.rpcErr != nil {
				wantStatus, wantCode = http.StatusBadGateway, "git_agent_error"
			}
			assert.Equal(t, wantStatus, rec.Code, rec.Body.String())
			var body struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, wantCode, body.Error)
			if tt.rpcErr == nil {
				// The node's own reason, never one inferred from the clone URL.
				assert.Equal(t, tt.message, body.Detail)
			} else {
				assert.Empty(t, body.Detail)
			}
			assert.Equal(t, before, after, "failed pulls must not change stored metadata")
		})
	}
}

// A failed git operation reports the node's reason next to its stable code,
// so the tenant sees why (repository not found, missing branch, bad path).
func TestGitAgentFailureReportsNodeMessage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	placeAccountOnAgentNode(t, db, accountID)
	store := repo.NewGitRepositoryRepo(db)
	token := accountToken(t, userID)
	const message = "git operation failed: git clone: exit status 128 (fatal: repository 'https://example.com/r.git/' not found)"
	const detail = "git operation failed: git clone: exit status 128 (fatal: repository '[redacted URL]' not found)"

	for _, tt := range []struct {
		name, method, path, body, code string
		existing                       bool
	}{
		{name: "create", method: http.MethodPost, path: "/git/repositories", body: `{"name":"site","repo_path":"repositories/site","clone_url":"https://example.com/r.git"}`, code: "git_create_failed"},
		{name: "pull", method: http.MethodPost, path: "/pull", code: "git_pull_failed", existing: true},
		{name: "deploy", method: http.MethodPost, path: "/deploy", body: `{"deploy_path":"public_html"}`, code: "git_deploy_failed", existing: true},
		{name: "delete", method: http.MethodDelete, code: "git_delete_failed", existing: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.path
			var before *models.GitRepository
			if tt.existing {
				g := &models.GitRepository{
					AccountID: accountID, Name: tt.name, RepoPath: "repositories/" + tt.name,
					CloneURL: "https://example.com/r.git", DefaultBranch: "main",
				}
				require.NoError(t, store.Create(t.Context(), g))
				t.Cleanup(func() { require.NoError(t, store.Delete(context.Background(), g.ID)) })
				var err error
				before, err = store.FindByID(t.Context(), g.ID)
				require.NoError(t, err)
				require.NotNil(t, before)
				path = "/git/repositories/" + g.ID.String() + tt.path
			}
			router := accountRouterWithInstallDialer(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
				return agentclient.Dial("example.com:443", agentclient.DialOptions{
					Insecure: true,
					Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, _ string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
						switch result := reply.(type) {
						case *agentv1.GitRepositoryResponse:
							result.Success, result.Message = false, message
						case *agentv1.DeleteRepositoryResponse:
							result.Success, result.Message = false, message
						default:
							t.Fatalf("unexpected reply %T", reply)
						}
						return nil
					})},
				})
			})

			rec := doJSON(t, router, token, tt.method, path, tt.body)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			var body struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tt.code, body.Error)
			assert.Equal(t, detail, body.Detail)
			if before != nil {
				after, err := store.FindByID(t.Context(), before.ID)
				require.NoError(t, err)
				assert.Equal(t, before, after, "a rejected operation must not change or delete stored metadata")
			} else {
				reserved, err := store.FindByAccountPath(t.Context(), accountID, "repositories/site")
				require.NoError(t, err)
				assert.Nil(t, reserved, "a rejected create must release the reservation")
			}
		})
	}
}

func TestGitRepositoryLimitHoldsForParallelCreates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	placeAccountOnAgentNode(t, db, accountID)
	store := repo.NewGitRepositoryRepo(db)
	token := accountToken(t, userID)
	router := accountRouterWithInstallDialer(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
		return agentclient.Dial("example.com:443", agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, _ string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				reply.(*agentv1.GitRepositoryResponse).Success = true
				return nil
			})},
		})
	})
	for i := range models.GitMaxPerAccount - 1 {
		require.NoError(t, store.Create(t.Context(), &models.GitRepository{
			AccountID: accountID, Name: fmt.Sprint(i), RepoPath: fmt.Sprintf("repositories/r%d", i),
		}))
	}

	// Hold the account until both requests wait for it, so that neither sees
	// the row of the other unless the limit is checked under the lock.
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(t.Context(), "SELECT 1 FROM accounts WHERE id=$1 FOR UPDATE", accountID)
	require.NoError(t, err)

	var wg sync.WaitGroup
	var created atomic.Int32
	for i := range 2 {
		wg.Go(func() {
			rec := doJSON(t, router, token, http.MethodPost, "/git/repositories",
				fmt.Sprintf(`{"name":"p%d","repo_path":"repositories/p%d"}`, i, i))
			switch rec.Code {
			case http.StatusCreated:
				created.Add(1)
			case http.StatusUnprocessableEntity:
				assert.Contains(t, rec.Body.String(), "git_limit_reached")
			default:
				t.Errorf("create %d: %d %s", i, rec.Code, rec.Body.String())
			}
		})
	}
	assert.Eventually(t, func() bool {
		var waiting int
		err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		return err == nil && waiting == 2
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	wg.Wait()
	assert.EqualValues(t, 1, created.Load())
	count, err := store.CountByAccount(t.Context(), accountID)
	require.NoError(t, err)
	assert.Equal(t, models.GitMaxPerAccount, count)
}
