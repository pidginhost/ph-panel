package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

type dbDeleteLog struct {
	mu    sync.Mutex
	names []string
}

func watchDatabaseDeletes(a *mailTestAccount) *dbDeleteLog {
	l := &dbDeleteLog{}
	a.dispatcher.On(service.EventDatabaseDeleted, func(_ context.Context, e service.Event) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.names = append(l.names, e.Database.Name)
	})
	return l
}

func (l *dbDeleteLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.names
	l.names = nil
	return out
}

func addTestDomain(t *testing.T, a *mailTestAccount, body map[string]any) string {
	t.Helper()
	if _, ok := body["name"]; !ok {
		body["name"] = "site-" + uuid.NewString()[:8] + ".test"
	}
	return requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains", mustJSON(t, body)), "domain")
}

func linkTestDatabase(t *testing.T, a *mailTestAccount, domainID string) string {
	t.Helper()
	id := uuid.MustParse(domainID)
	name := "wp_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	require.NoError(t, repo.NewDatabaseRepo(a.db).Create(t.Context(), &models.Database{
		AccountID: a.accountID, DomainID: &id, Name: name, Engine: models.DbClusterEngineMariaDB,
	}))
	return name
}

func databaseExists(t *testing.T, a *mailTestAccount, name string) bool {
	t.Helper()
	var n int
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM databases WHERE account_id=$1 AND name=$2`, a.accountID, name).Scan(&n))
	return n == 1
}

func removeDomainFiles(t *testing.T, a *mailTestAccount, domainID, query string) string {
	t.Helper()
	rec := doJSON(t, a.router, a.token, "DELETE", "/domains/"+domainID+query, "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	var body struct {
		Data struct {
			Files string `json:"files"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	// Audit entries are written asynchronously.
	var audited string
	require.Eventually(t, func() bool {
		return a.db.QueryRowContext(t.Context(),
			`SELECT coalesce(details->>'files', '') FROM audit_logs WHERE resource_id=$1 AND action='delete' AND resource_type='domain'`,
			domainID).Scan(&audited) == nil
	}, 5*time.Second, 20*time.Millisecond, "domain delete must be audited")
	require.Equal(t, body.Data.Files, audited, "audit log must record the files decision")
	return body.Data.Files
}

// An addon added without a document root serves public_html, the account's
// main site. Deleting it must not wipe that directory or the databases of
// sites that live in it.
func TestRemoveDomainKeepsSharedDocumentRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	dbs := watchDatabaseDeletes(a)
	addon := addTestDomain(t, a, map[string]any{"type": "addon"})
	wpDB := linkTestDatabase(t, a, addon)

	require.Equal(t, "shared", removeDomainFiles(t, a, addon, ""))
	require.True(t, databaseExists(t, a, wpDB), "a shared site's database must survive")
	require.Empty(t, dbs.take())
}

func TestRemoveDomainWipesItsOwnDocumentRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	var wiped []string
	stubDomainFileDelete(t, a, func(ctx context.Context, req *agentv1.DeleteRequest) (bool, error) {
		require.NoError(t, ctx.Err())
		require.Equal(t, a.accountID.String(), req.TenantId)
		wiped = append(wiped, req.Path)
		return true, nil
	})
	dbs := watchDatabaseDeletes(a)
	addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/own"})
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addon+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "sites/own/blog"})), "subdomain")
	wpDB := linkTestDatabase(t, a, addon)

	require.Equal(t, "wiped", removeDomainFiles(t, a, addon, ""))
	require.False(t, databaseExists(t, a, wpDB))
	require.Equal(t, []string{wpDB}, dbs.take(), "the node must be told to drop the database")
	require.Equal(t, []string{"sites/own"}, wiped, "deleted children must not count as live users of the root")
}

// Intercept the client RPC without starting a server or contacting a node.
func stubDomainFileDelete(t *testing.T, a *mailTestAccount, remove func(context.Context, *agentv1.DeleteRequest) (bool, error)) {
	t.Helper()
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(func(_ uuid.UUID, _ string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///unused",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				require.Equal(t, "/agent.v1.FileService/Delete", method)
				success, err := remove(ctx, req.(*agentv1.DeleteRequest))
				reply.(*agentv1.DeleteResponse).Success = success
				return err
			}))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	})
	users := repo.NewUserRepo(a.db)
	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, users, nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(a.db))
	h := account.NewHandler(a.db, config.Load(), service.NewAuditLogger(a.db), a.dispatcher, pusher)
	h.Routes(router)
	a.router = router
}

func rejectDomainFileDelete(t *testing.T, a *mailTestAccount) {
	t.Helper()
	stubDomainFileDelete(t, a, func(context.Context, *agentv1.DeleteRequest) (bool, error) {
		t.Error("retained files must not be sent to the file service for deletion")
		return true, nil
	})
}

func TestRemoveDomainReportsFailedWipe(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, failure := range []string{"no pusher", "rpc error", "unsuccessful response"} {
		t.Run(failure, func(t *testing.T) {
			a := setupMailTestAccount(t)
			if failure != "no pusher" {
				stubDomainFileDelete(t, a, func(context.Context, *agentv1.DeleteRequest) (bool, error) {
					if failure == "rpc error" {
						return false, errors.New("node unavailable")
					}
					return false, nil
				})
			}
			addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/failed"})
			name := linkTestDatabase(t, a, addon)
			dbs := watchDatabaseDeletes(a)
			require.Equal(t, "failed", removeDomainFiles(t, a, addon, ""))
			require.True(t, databaseExists(t, a, name), "failed wipes must retain app databases")
			require.Empty(t, dbs.take(), "rolled-back removals must not reach the agent")
		})
	}
}

func TestRemoveDomainDoesNotRetryRetainedData(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/retained"})
	name := linkTestDatabase(t, a, addon)
	require.Equal(t, "kept", removeDomainFiles(t, a, addon, "?keep_files=true"))
	stubDomainFileDelete(t, a, func(context.Context, *agentv1.DeleteRequest) (bool, error) {
		t.Error("a repeated delete must not wipe previously retained files")
		return true, nil
	})
	resp := doJSON(t, a.router, a.token, "DELETE", "/domains/"+addon, "")
	require.Equal(t, 404, resp.Code, resp.Body.String())
	require.True(t, databaseExists(t, a, name))
}

func TestRemoveDomainDeliversDeletesAfterCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.dispatcher.On(service.EventSubdomainDeleted, func(context.Context, service.Event) { cancel() })
	var databaseContextErr error
	a.dispatcher.On(service.EventDatabaseDeleted, func(ctx context.Context, _ service.Event) { databaseContextErr = ctx.Err() })
	dbs := watchDatabaseDeletes(a)
	stubDomainFileDelete(t, a, func(ctx context.Context, _ *agentv1.DeleteRequest) (bool, error) {
		cancel()
		require.NoError(t, ctx.Err(), "committed cleanup must outlive the request")
		return true, nil
	})
	addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/canceled"})
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addon+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "sites/canceled/blog"})), "subdomain")
	name := linkTestDatabase(t, a, addon)
	req := httptest.NewRequest("DELETE", "/domains/"+addon, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp := httptest.NewRecorder()
	a.router.ServeHTTP(resp, req)
	require.Equal(t, 200, resp.Code, resp.Body.String())
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Equal(t, []string{name}, dbs.take())
	require.NoError(t, databaseContextErr, "database routing must still be able to read placement")
}

func TestRemoveDomainLocksDocumentRootThroughWipe(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, change := range []string{"domain", "subdomain", "document root"} {
		t.Run(change, func(t *testing.T) {
			a := setupMailTestAccount(t)
			addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/locked"})
			other := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/other"})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			writer, err := a.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer writer.Rollback() //nolint:errcheck
			var pid int
			require.NoError(t, writer.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			done := make(chan error, 1)
			stubDomainFileDelete(t, a, func(context.Context, *agentv1.DeleteRequest) (bool, error) {
				go func() {
					err := claimTestDocumentRoot(ctx, writer, a.accountID, uuid.MustParse(other), change)
					if err == nil {
						err = writer.Commit()
					}
					done <- err
				}()
				require.Eventually(t, func() bool {
					var waiting bool
					err := a.db.QueryRowContext(ctx, `SELECT EXISTS (
						SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock')`, pid).Scan(&waiting)
					return err == nil && (waiting || len(done) != 0)
				}, 5*time.Second, 10*time.Millisecond)
				require.Empty(t, done, "a site must not claim the root during its wipe")
				return true, nil
			})
			require.Equal(t, "wiped", removeDomainFiles(t, a, addon, ""))
			select {
			case err := <-done:
				require.NoError(t, err, "the writer must proceed after the wipe releases the account")
			case <-ctx.Done():
				t.Fatal("document root writer did not finish")
			}
		})
	}
}

func claimTestDocumentRoot(ctx context.Context, tx *sql.Tx, accountID, parentID uuid.UUID, change string) error {
	switch change {
	case "domain":
		return repo.NewDomainRepo(tx).Create(ctx, &models.Domain{
			AccountID: accountID, Name: "new-" + uuid.NewString()[:8] + ".test",
			Type: models.DomainTypeAddon, Status: models.DomainStatusActive, DocumentRoot: "sites/locked",
		})
	case "subdomain":
		return repo.NewSubdomainRepo(tx).Create(ctx, &models.Subdomain{
			AccountID: accountID, DomainID: parentID, Prefix: "new",
			Status: models.DomainStatusActive, DocumentRoot: "sites/locked/blog",
		})
	default:
		return repo.NewDomainRepo(tx).SetDocumentRoot(ctx, parentID, "sites/locked")
	}
}

func TestRemoveDomainRechecksSharingAfterDeleteCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/claimed"})
	other := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/other"})
	name := linkTestDatabase(t, a, addon)
	dbs := watchDatabaseDeletes(a)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	writer, err := a.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer writer.Rollback() //nolint:errcheck
	_, err = repo.NewAccountRepo(writer).FindByIDForUpdate(ctx, a.accountID)
	require.NoError(t, err)
	req := httptest.NewRequest("DELETE", "/domains/"+addon, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.router.ServeHTTP(resp, req)
	}()
	require.Eventually(t, func() bool {
		var status string
		err := a.db.QueryRowContext(ctx, `SELECT status FROM domains WHERE id=$1`, addon).Scan(&status)
		return err == nil && status == models.DomainStatusDeleted
	}, 5*time.Second, 10*time.Millisecond, "the delete must commit before waiting on data cleanup")
	require.NoError(t, repo.NewDomainRepo(writer).SetDocumentRoot(ctx, uuid.MustParse(other), "sites/claimed"))
	require.NoError(t, writer.Commit())
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("domain deletion did not finish")
	}
	require.Equal(t, 200, resp.Code, resp.Body.String())
	var body struct {
		Data struct {
			Files string `json:"files"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
	require.Equal(t, "shared", body.Data.Files)
	require.True(t, databaseExists(t, a, name))
	require.Empty(t, dbs.take())
}

func TestRemoveDomainKeepsDirectoryHoldingAnotherSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	outer := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/outer"})
	inner := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/inner"})
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+inner+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "sites/outer/blog"})), "subdomain")

	require.Equal(t, "shared", removeDomainFiles(t, a, outer, ""), "another domain's subdomain serves a directory inside it")
}

func TestRemoveParkedDomainNeverWipes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	target := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/target"})
	parked := addTestDomain(t, a, map[string]any{"type": "parked", "alias_target_domain_id": target})

	require.Equal(t, "shared", removeDomainFiles(t, a, parked, ""))
}

func TestRemoveDomainKeepFilesSkipsCascade(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	rejectDomainFileDelete(t, a)
	dbs := watchDatabaseDeletes(a)
	addon := addTestDomain(t, a, map[string]any{"type": "addon", "document_root": "sites/kept"})
	wpDB := linkTestDatabase(t, a, addon)

	require.Equal(t, "kept", removeDomainFiles(t, a, addon, "?keep_files=true"))
	require.True(t, databaseExists(t, a, wpDB))
	require.Empty(t, dbs.take())
}
