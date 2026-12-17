package service_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func newDedicatedReplay(t *testing.T) (*staticReplay, *models.Domain) {
	t.Helper()
	ctx := t.Context()
	db := openPusherTestDB(t)
	node := seedNode(t, db)
	_, err := db.Exec("UPDATE nodes SET node_type='static', agent_url='https://127.0.0.1:0' WHERE id=$1", node)
	require.NoError(t, err)
	marker := "s" + uuid.NewString()[:8]
	owner := uuid.New()
	_, err = db.Exec("INSERT INTO users (id,username,email,password_hash,role) VALUES ($1,$2,$3,'x','owner')", owner, "o"+marker, "o"+marker+"@example.test")
	require.NoError(t, err)
	plan := &models.Plan{Name: marker, Kind: models.KindStatic, MaxDomains: 2}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, plan))
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM accounts WHERE reseller_id=$1", "DELETE FROM users WHERE parent_id=$1 OR id=$1"} {
			_, err := db.Exec(q, owner)
			require.NoError(t, err)
		}
		_, err := db.Exec("DELETE FROM plans WHERE id=$1", plan.ID)
		require.NoError(t, err)
	})
	r := wireStaticReplay(t, &staticPushFixture{db: db, nodeID: node})
	r.heartbeat(t, time.Now())
	acct, _, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{
		Username: marker, Email: marker + "@example.test", Password: "testpass",
		MainDomain: marker + ".example.test", ResellerID: owner, PlanID: &plan.ID, NodeID: &node,
	})
	require.NoError(t, err)
	r.accountID = acct.ID
	domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	return r, &domains[0]
}

func (r *staticReplay) heartbeat(t *testing.T, at time.Time) {
	t.Helper()
	require.NoError(t, repo.NewNodeHealthRepo(r.db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: r.nodeID, ReceivedAt: at, Capabilities: []string{"static_sites_v1", "node_profile_static_v1"},
	}))
}

func TestOfflineStaticSiteCreationAndRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, main := newDedicatedReplay(t)
	cfg := config.Load()
	cfg.HeartbeatStaleAfter = time.Minute
	shutdown := api.NewShutdownHooks()
	router := api.NewRouter(api.Deps{DB: r.db, Config: cfg, OnShutdown: shutdown})
	t.Cleanup(shutdown.Run)
	const path = "/api/account/domains"
	name := "new." + main.Name
	call := func(accountID uuid.UUID, method, url string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(`{"name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		if accountID != uuid.Nil {
			account, err := repo.NewAccountRepo(r.db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			token, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, account.UserID, "user@example.test", "user", models.RoleAccount, 0)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, "%s %s: %s", method, url, rec.Body.String())
		if want == http.StatusServiceUnavailable {
			require.Contains(t, rec.Body.String(), "target node is offline")
		}
	}
	r.heartbeat(t, time.Now().Add(-3*time.Minute))
	hosting := newStaticPushFixture(t, r.db)
	call(uuid.Nil, http.MethodPost, path, http.StatusUnauthorized)
	call(hosting.accountID, http.MethodPost, path, http.StatusServiceUnavailable)
	call(r.accountID, http.MethodDelete, path+"/"+main.ID.String(), http.StatusServiceUnavailable)
	call(r.accountID, http.MethodPost, path+"/"+main.ID.String()+"/static-site/deploys", http.StatusServiceUnavailable)
	call(r.accountID, http.MethodPost, path, http.StatusCreated)
	d, err := repo.NewDomainRepo(r.db).FindActiveByName(t.Context(), name)
	require.NoError(t, err)
	require.NotNil(t, d)
	require.Equal(t, r.accountID, d.AccountID)
	site, err := repo.NewStaticSiteRepo(r.db).Find(t.Context(), d.ID)
	require.NoError(t, err)
	require.NotNil(t, site)
	require.Nil(t, site.ActiveRelease)
	r.heartbeat(t, time.Now())
	require.NoError(t, r.resync.PushNodeState(t.Context(), r.nodeID))
	r.node.mu.Lock()
	defer r.node.mu.Unlock()
	for _, domain := range r.node.accounts[r.accountID.String()] {
		if domain.Name == name {
			require.True(t, domain.GetStaticSite().GetPlaceholder())
			require.Equal(t, name, domain.GetStaticSite().GetCanonicalName())
			return
		}
	}
	t.Fatal("resync did not send the new domain")
}

func TestDedicatedReplayRemovesSiteReusedAsAlias(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, main := newDedicatedReplay(t)
	ctx := t.Context()
	old := &models.Domain{AccountID: r.accountID, Name: "old." + main.Name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
	require.NoError(t, service.NewLimitChecker(r.db).AddDomain(ctx, old))
	r.repair(t)
	require.Contains(t, r.node.held(r.accountID), old.Name)
	r.gone(t, old)
	sites := staticsite.NewService(r.db, nil, service.NewLimitChecker(r.db), nil, nil, time.Minute)
	require.NoError(t, sites.AddName(ctx, main, old.Name))
	require.NoError(t, r.replay(ctx, r.accountID))
	sent, refused := r.node.take()
	require.Empty(t, refused)
	require.Equal(t, []string{"remove " + old.Name, main.Name}, sent)
	require.Equal(t, map[string]string{main.Name: main.Name}, r.node.held(r.accountID))
	r.node.mu.Lock()
	defer r.node.mu.Unlock()
	require.Equal(t, []string{old.Name}, r.node.accounts[r.accountID.String()][0].GetAliases())
}

func TestDelayedDeletePreservesOtherVhosts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := t.Context()
	preserved := func(t *testing.T, r *staticReplay, old *models.Domain) {
		t.Helper()
		push, result := service.SynchronousAgentPushes(ctx)
		r.events.Emit(push, service.Event{Type: service.EventDomainDeleted, AccountID: r.accountID, Domain: old})
		require.NoError(t, result())
		sent, _ := r.node.take()
		require.Empty(t, sent)
		require.Contains(t, r.node.held(r.accountID), old.Name)
	}
	t.Run("hosting parked domain", func(t *testing.T) {
		r := newStaticReplay(t)
		main := r.domain(t, "main.example", models.DomainTypeMain, "public_html", nil)
		old := r.domain(t, "former.example", models.DomainTypeAddon, "public_html/old", nil)
		r.repair(t)
		r.gone(t, old)
		r.domain(t, old.Name, models.DomainTypeParked, main.DocumentRoot, &main.ID)
		preserved(t, r, old)
	})
	t.Run("foreign alias and same-account replacement", func(t *testing.T) {
		r, main := newDedicatedReplay(t)
		_, other := newDedicatedReplay(t)
		name := "old-" + main.Name
		add := func() *models.Domain {
			d := &models.Domain{AccountID: r.accountID, Name: name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
			require.NoError(t, service.NewLimitChecker(r.db).AddDomain(ctx, d))
			return d
		}
		old := add()
		r.repair(t)
		r.gone(t, old)
		sites := staticsite.NewService(r.db, nil, service.NewLimitChecker(r.db), nil, nil, time.Minute)
		require.NoError(t, sites.AddName(ctx, other, name))
		preserved(t, r, old)
		require.NoError(t, sites.RemoveName(ctx, other, name))
		add()
		preserved(t, r, old)
	})
}
