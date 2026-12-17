//go:build phctl_integration

package account

import (
	"context"
	"database/sql"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// TestCLIPublish runs inside scripts/static-site-test/run.sh with a private
// PostgreSQL database and the Linux agent worker from the agent checkout.
func TestCLIPublish(t *testing.T) {
	require.FileExists(t, "/fixture/check.sh")
	require.FileExists(t, "/usr/local/bin/worker.test")
	fixturePlan, fixtureSite := hostingPlan, hostingSite
	if os.Getenv("PHCTL_TEST_STATIC_NODE") == "1" {
		fixturePlan, fixtureSite = dedicatedPlan, dedicatedSite
	}
	ctx := t.Context()
	db, err := sql.Open("postgres", "host=/var/run/postgresql user=root dbname=static_test sslmode=disable")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	hash, err := auth.HashPassword(uuid.NewString())
	require.NoError(t, err)
	owner := &models.User{Email: "owner@example.test", Username: "testowner", PasswordHash: hash, Role: models.RoleOwner, DisplayName: "Owner", Status: models.StatusActive}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, owner))
	node := &models.Node{Name: "testnode", Hostname: "node.example.test", IPAddress: "127.0.0.1", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 10, AgentURL: "127.0.0.1:19090", AgentToken: "fixture"}
	planID, caps := fixturePlan(t, db, node)
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{NodeID: node.ID, ReceivedAt: time.Now().UTC(), Capabilities: caps}))
	acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{Username: "alice", Email: "alice@example.test", Password: uuid.NewString(), ResellerID: owner.ID, PlanID: planID, NodeID: &node.ID, MainDomain: "demo.example.test"})
	require.NoError(t, err)
	domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	d := domains[0]
	push := fixtureSite(t, db, acct, user, &d)
	raw, tokenHash, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	tokens := repo.NewAPITokenRepo(db)
	require.NoError(t, tokens.Create(ctx, &models.APIToken{UserID: user.ID, Name: "test", TokenHash: tokenHash, Scopes: []string{"sites:domain:" + d.ID.String()}}))

	worker := exec.CommandContext(ctx, "/usr/local/bin/worker.test", "-test.run=^TestCLIWorker$", "-test.v")
	worker.Env = append(os.Environ(), "TEST_ACCOUNT="+acct.ID.String(), "TEST_DOMAIN="+d.Name, "PHPANEL_TEST_NGINX=/usr/sbin/nginx")
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	require.NoError(t, worker.Start())
	require.Eventually(t, func() bool { _, err := os.Stat("/tmp/node-ready"); return err == nil }, 10*time.Second, 100*time.Millisecond)
	dial := func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		conn, err := grpc.NewClient("127.0.0.1:19090", grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, nil, err
		}
		return agentv1.NewSiteServiceClient(conn), conn.Close, nil
	}
	events := service.NewEventDispatcher()
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) {
		if e.AccountID == acct.ID && e.Domain.ID == d.ID {
			if err := push(); err != nil {
				t.Error(err)
			}
		}
	})
	audit := service.NewAuditLogger(db)
	h := NewHandler(db, config.Load(), audit, events, nil)
	defer h.Shutdown()
	h.staticSites = staticsite.NewService(db, events, service.NewLimitChecker(db), dial, nil, time.Minute)
	runner := staticsite.NewRunner(h.staticSites, staticsite.RunnerConfig{Claimant: "test", Tick: 100 * time.Millisecond})
	h.staticDeploys = staticsite.NewDeploys(db, dial, time.Minute).WithWake(runner.Wake)
	router := chi.NewRouter()
	router.Route("/api/static-deploys", staticdeploy.NewHandler(h.staticDeploys, audit).Routes)
	router.Route("/api/account", func(r chi.Router) {
		r.Use(mw.APITokenAuthenticator(tokens, repo.NewUserRepo(db), []string{uuid.NewString()}, nil))
		r.Use(mw.RequireRole(models.RoleAccount))
		r.Use(mw.AccountScope(db))
		h.Routes(r)
	})
	srv := httptest.NewTLSServer(router)
	defer srv.Close()
	runCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runner.Start(runCtx) }()
	defer func() { cancel(); <-stopped }()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile("/tmp/test-ca.pem", ca, 0600))
	cli := exec.CommandContext(ctx, "bash", "/fixture/check.sh")
	cli.Env = append(os.Environ(), "SITE_TOKEN="+raw, "DEPLOY_URL="+srv.URL+"/api/account/domains/"+d.ID.String()+"/static-site/deploys")
	cli.Stdout, cli.Stderr = os.Stdout, os.Stderr
	require.NoError(t, cli.Run())
	require.NoError(t, os.WriteFile("/tmp/done", nil, 0600))
	require.NoError(t, worker.Wait())
}
