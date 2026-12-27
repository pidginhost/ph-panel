//go:build phctl_integration

package account

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/servicev1"
	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// These files are also built into panels from before the switch for earlier
// versions, so they name nothing that only newer ones have.

const (
	// This isolated node has no heartbeat loop. Its one report must stay
	// fresh for the full fixture, including the 1 GiB upload.
	fixtureHeartbeatTTL = 15 * time.Minute
	// revisionsCapability is models.StaticRevisionsCapability.
	revisionsCapability = "static_revisions_v1"
	// The account as the client area knows it: its reference in the service
	// API and the number of its service.
	serviceRef = "test-ref-alice"
	serviceID  = "7"
)

// TestCLIPublish runs inside scripts/static-site-test/run.sh with a private
// PostgreSQL database and the Linux agent worker from the agent checkout.
func TestCLIPublish(t *testing.T) {
	script := "/fixture/" + os.Getenv("PHCTL_TEST_SCRIPT")
	require.FileExists(t, script)
	require.FileExists(t, "/usr/local/bin/worker.test")
	dedicated := os.Getenv("PHCTL_TEST_STATIC_NODE") == "1"
	fixturePlan, fixtureSite := hostingPlan, hostingSite
	if dedicated {
		fixturePlan, fixtureSite = dedicatedPlan, dedicatedSite
	}
	ctx := t.Context()
	db, err := sql.Open("postgres", "host=/var/run/postgresql user=root dbname=static_test sslmode=disable")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	if os.Getenv("PHCTL_TEST_LARGE") == "1" {
		require.NoError(t, repo.NewSystemSettingsRepo(db).Set(ctx, staticsite.SettingMaxArchiveBytes, "1153433600"))
	}
	hash, err := auth.HashPassword(uuid.NewString())
	require.NoError(t, err)
	owner := &models.User{Email: "owner@example.test", Username: "testowner", PasswordHash: hash, Role: models.RoleOwner, DisplayName: "Owner", Status: models.StatusActive}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, owner))
	node := &models.Node{Name: "testnode", Hostname: "node.example.test", IPAddress: "127.0.0.1", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 10, AgentURL: "127.0.0.1:19090", AgentToken: "fixture"}
	plan := staticPlan(t, db, owner)
	planID, caps := fixturePlan(plan, node)
	if os.Getenv("PHCTL_TEST_NODE_REVISIONS") == "1" {
		caps = append(caps, revisionsCapability)
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{NodeID: node.ID, ReceivedAt: time.Now().UTC(), Capabilities: caps}))
	// The product's own messages and hooks, over a connection without TLS.
	pusher := service.NewApplyChangePusher(db, nil, nil)
	hooks := service.NewAgentPushHooks(pusher, db, nil, nil)
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	type customer struct {
		id, domain        uuid.UUID
		name, token, full string
		create            func()
	}
	tokens := repo.NewAPITokenRepo(db)
	setup := func(username, host string) customer {
		t.Helper()
		acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{Username: username, Email: username + "@example.test", Password: uuid.NewString(), ResellerID: owner.ID, PlanID: planID, NodeID: &node.ID, MainDomain: host})
		require.NoError(t, err)
		domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
		require.NoError(t, err)
		require.Len(t, domains, 1)
		d := domains[0]
		fixtureSite(t, db, acct, &d)
		token := func(name, scope string) string {
			raw, tokenHash, err := auth.GenerateAPIToken()
			require.NoError(t, err)
			require.NoError(t, tokens.Create(ctx, &models.APIToken{UserID: user.ID, Name: name, TokenHash: tokenHash, Scopes: []string{scope}}))
			return raw
		}
		create := func() {
			req, err := hooks.TenantCreateRequest(ctx, acct.ID, acct, user.Username, &d)
			require.NoError(t, err)
			result, err := pusher.Push(ctx, node.ID, req)
			require.NoError(t, err)
			require.True(t, result.GetSuccess(), "create the account on the node: %v", result)
		}
		return customer{acct.ID, d.ID, host, token("test", "sites:domain:"+d.ID.String()), token("full", "*"), create}
	}
	first := setup("alice", "demo.example.test")
	customers := []customer{first}
	if os.Getenv("PHCTL_TEST_CONCURRENT") == "1" {
		require.True(t, dedicated)
		customers = append(customers, setup("bob", "other.example.test"))
	}
	// The billing system's access to the first account.
	var clientID uuid.UUID
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO service_clients (owner_id,node_id,name,plan_id) VALUES ($1,$2,'client area',$3) RETURNING id`, owner.ID, node.ID, plan.ID).Scan(&clientID))
	_, err = db.ExecContext(ctx, `INSERT INTO service_accounts (client_id,ref,owner,account_id,original_id,node_id,username,sites,disk_mb,bandwidth_mb)
		VALUES ($1,$2,'test-owner',$3,$3,$4,'alice',1,$5,1024)`, clientID, serviceRef, first.id, node.ID, plan.DiskSpaceMB)
	require.NoError(t, err)
	_, credential, err := repo.NewServiceClientRepo(db).IssueCredential(ctx, clientID, []string{"127.0.0.1"}, nil)
	require.NoError(t, err)

	accounts := "TEST_ACCOUNTS=alice=" + first.id.String()
	if len(customers) > 1 {
		accounts += ",bob=" + customers[1].id.String()
	}
	nodeEnded := runNode(ctx, append(os.Environ(), accounts, "PHPANEL_TEST_NGINX=/usr/sbin/nginx"))
	require.Eventually(t, func() bool { _, err := os.Stat("/tmp/node-ready"); return err == nil }, 10*time.Second, 100*time.Millisecond)
	for _, c := range customers {
		c.create()
	}

	audit := service.NewAuditLogger(db)
	cfg := config.Load()
	cfg.HeartbeatStaleAfter = fixtureHeartbeatTTL
	h := NewHandler(db, cfg, audit, events, pusher)
	defer h.Shutdown()
	sites := staticsite.NewServiceFromPusher(db, events, service.NewLimitChecker(db), pusher, fixtureHeartbeatTTL)
	runner := staticsite.NewRunner(sites, staticsite.RunnerConfig{Claimant: "test", Tick: 100 * time.Millisecond})
	h.staticDeploys.WithWake(runner.Wake)
	billing := servicev1.New(db, &service.EventWiring{Events: events, Pusher: pusher}, h.staticDeploys, cfg, audit, func() {})
	defer billing.Shutdown()
	router := chi.NewRouter()
	router.Route("/api/static-deploys", staticdeploy.NewHandler(h.staticDeploys, audit).Routes)
	router.Route("/api/account", func(r chi.Router) {
		r.Use(mw.APITokenAuthenticator(tokens, repo.NewUserRepo(db), []string{uuid.NewString()}, nil))
		r.Use(mw.RequireRole(models.RoleAccount))
		r.Use(mw.AccountScope(db))
		h.Routes(r)
	})
	router.Route("/api/service/v1", func(r chi.Router) {
		r.Use(mw.ServiceClientAuth(repo.NewServiceClientRepo(db), nil))
		billing.Routes(r)
	})
	router.Handle("/api/hosting/hosting/"+serviceID+"/revisions/", clientArea(router, credential))
	srv := httptest.NewTLSServer(router)
	defer srv.Close()
	runCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { defer close(stopped); runner.Start(runCtx) }()
	defer func() { cancel(); <-stopped }()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile("/tmp/test-ca.pem", ca, 0600))
	cli := exec.CommandContext(ctx, "bash", script)
	siteURL := func(c customer) string {
		return srv.URL + "/api/account/domains/" + c.domain.String() + "/static-site"
	}
	cli.Env = append(os.Environ(), "SITE_TOKEN="+first.token, "DEPLOY_URL="+siteURL(first)+"/deploys",
		"PANEL_URL="+srv.URL, "SITE_URL="+siteURL(first), "FULL_TOKEN="+first.full, "ACCOUNT_ID="+first.id.String(),
		"SERVICE_TOKEN="+credential, "SERVICE_REF="+serviceRef, "SERVICE_ID="+serviceID)
	if len(customers) > 1 {
		cli.Env = append(cli.Env, "SECOND_TOKEN="+customers[1].token, "SECOND_URL="+siteURL(customers[1])+"/deploys")
	}
	cli.Stdout, cli.Stderr = os.Stdout, os.Stderr
	require.NoError(t, cli.Run())
	switch {
	case os.Getenv("PHCTL_TEST_SCRIPT") != "check.sh":
	case len(customers) > 1:
		for _, c := range customers {
			var total, delta int64
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*),max(total_bytes) FILTER (WHERE note='delta') FROM static_deploys WHERE domain_id=$1", c.domain).Scan(&total, &delta))
			require.Equal(t, int64(2), total)
			require.Positive(t, delta)
			require.Less(t, delta, int64(4096))
			t.Logf("%s incremental payload %d bytes", c.name, delta)
		}
	default:
		var identical int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM static_deploys WHERE domain_id=$1 AND note='identical'", first.domain).Scan(&identical))
		require.Zero(t, identical, "unchanged builds must never open a deploy")
		var initial, delta int64
		for note, dest := range map[string]*int64{"first": &initial, "delta": &delta} {
			require.NoError(t, db.QueryRowContext(ctx, "SELECT total_bytes FROM static_deploys WHERE domain_id=$1 AND note=$2", first.domain, note).Scan(dest))
		}
		t.Logf("Initial upload %d bytes, incremental upload %d bytes", initial, delta)
		require.Greater(t, initial, int64(9<<20))
		require.Positive(t, delta)
		require.Less(t, delta, int64(4096))
	}
	require.NoError(t, os.WriteFile("/tmp/done", nil, 0600))
	require.NoError(t, <-nodeEnded)
}

// runNode runs the agent's worker. After one that ended on node-stop it runs
// the binary that the script then names in node-start, on the same homes. The
// answer is the first failure, or nil after the last checks.
func runNode(ctx context.Context, env []string) <-chan error {
	ended := make(chan error, 1)
	run := func(binary string) error {
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestCLIWorker$", "-test.v", "-test.timeout=14m")
		cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stdout, os.Stderr
		return cmd.Run()
	}
	go func() {
		binary := os.Getenv("PHCTL_TEST_FIRST_NODE")
		for {
			if err := run(binary); err != nil {
				ended <- err
				return
			}
			if _, err := os.Stat("/tmp/node-stopped"); err != nil {
				ended <- nil
				return
			}
			for {
				name, err := os.ReadFile("/tmp/node-start")
				if err == nil && len(name) > 0 {
					binary = strings.TrimSpace(string(name))
					if err := errors.Join(os.Remove("/tmp/node-start"), os.Remove("/tmp/node-stopped")); err != nil {
						ended <- err
						return
					}
					break
				}
				select {
				case <-ctx.Done():
					ended <- ctx.Err()
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
	}()
	return ended
}

// clientArea stands in for the client area's API, which phctl asks for the
// switch. It passes the panel's object on unchanged and gives refusals the
// client area's form and status, as the contract between the two says.
func clientArea(panel http.Handler, credential string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token client-area" {
			http.Error(w, "{}", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "{}", http.StatusBadRequest)
			return
		}
		inner := httptest.NewRequest(r.Method, "/api/service/v1/accounts/"+serviceRef+"/revisions", bytes.NewReader(body))
		inner.RemoteAddr = "127.0.0.1:1"
		inner.Header.Set("Authorization", "Bearer "+credential)
		got := httptest.NewRecorder()
		panel.ServeHTTP(got, inner)
		status, answer := got.Code, got.Body.Bytes()
		if status >= 400 {
			var refusal struct{ Code, Message string }
			_ = json.Unmarshal(answer, &refusal)
			switch refusal.Code {
			case "confirmation_required":
				status = http.StatusBadRequest
			case "not_found": // a panel from before the switch
				status, refusal.Code = http.StatusConflict, "node_unsupported"
			}
			answer, _ = json.Marshal(map[string]any{"code": refusal.Code, "message": refusal.Message, "extra": map[string]any{}})
			if got.Code == http.StatusNotFound && r.Method == http.MethodGet {
				status, answer = http.StatusOK, []byte(`{"available":false,"enabled":false,"keep":0,"pending":false,"versions":null,"bytes":null}`)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(answer)
	}
}
