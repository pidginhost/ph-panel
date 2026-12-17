package service_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func TestStaticNodePlacementAndProvisioning(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := t.Context()
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	marker := "s" + uuid.NewString()[:8]
	n := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.10", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 1}
	nodes, health := repo.NewNodeRepo(db), repo.NewNodeHealthRepo(db)
	require.NoError(t, nodes.Create(ctx, n))
	plan := &models.Plan{Name: marker, Kind: "static", MaxDomains: 2}
	host := &models.Plan{Name: marker + "host"}
	for _, p := range []*models.Plan{plan, host} {
		require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
	}
	owner := uuid.New()
	_, err := db.Exec("INSERT INTO users (id,username,email,password_hash,role) VALUES ($1,$2,$3,'x','owner')", owner, "o"+marker, "o"+marker+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM accounts WHERE node_id=$1", "DELETE FROM node_health WHERE node_id=$1", "DELETE FROM nodes WHERE id=$1"} {
			_, err := db.Exec(q, n.ID)
			require.NoError(t, err)
		}
		_, err := db.Exec("DELETE FROM users WHERE parent_id=$1 OR id=$1", owner)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM plans WHERE id IN ($1,$2)", host.ID, plan.ID)
		require.NoError(t, err)
	})
	placer := service.NewPlacer(nodes, health, 0)
	allowed := []uuid.UUID{n.ID}
	svc := service.NewAccountService(db, service.NewNodeProvisionService(db), nil)
	input := service.CreateAccountInput{Username: marker, Email: marker + "@example.test", Password: "testpass", ResellerID: owner, PlanID: &plan.ID, NodeID: &n.ID, MainDomain: marker + ".example.test"}
	caps := []string{"static_sites_v1", "node_profile_static_v1"}
	beat := func(at time.Time, c []string) {
		require.NoError(t, health.Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: at, Capabilities: c}))
	}
	for i, c := range [][]string{nil, caps[:1], caps[1:], caps} {
		at := time.Now()
		if i == 3 {
			at = at.Add(-3 * time.Minute)
		}
		beat(at, c)
		_, err = placer.PickNodeAllowed(ctx, &plan.ID, allowed)
		require.ErrorIs(t, err, service.ErrNoEligibleNode)
		_, _, err = svc.CreateAccount(ctx, input)
		require.ErrorIs(t, err, service.ErrNoEligibleNode)
	}
	beat(time.Now(), caps)
	for _, p := range []*uuid.UUID{nil, &host.ID} {
		_, err = placer.PickNodeAllowed(ctx, p, allowed)
		require.ErrorIs(t, err, service.ErrNoEligibleNode)
	}
	picked, err := placer.PickNodeAllowed(ctx, &plan.ID, allowed)
	require.NoError(t, err)
	require.Equal(t, n.ID, picked.ID)
	input.NodeID = nil
	input.AllowedNodeIDs = allowed
	acct, _, err := svc.CreateAccount(ctx, input)
	require.NoError(t, err)
	require.Equal(t, "static", string(acct.Kind))
	require.Equal(t, "static", acct.RuntimeName)
	require.ErrorIs(t, service.CheckPlacement(ctx, db, n, models.KindStatic), service.ErrNoEligibleNode)
	require.Nil(t, acct.DbClusterID)
	_, err = placer.PickNodeAllowed(ctx, &plan.ID, allowed)
	require.ErrorIs(t, err, service.ErrNoEligibleNode)
	_, _, _, err = svc.ChangeAccountPlan(ctx, acct.ID, host.ID)
	require.ErrorContains(t, err, "plan_kind_mismatch")
	ds, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, ds, 1)
	require.Equal(t, models.StaticDocumentRoot(input.MainDomain), ds[0].DocumentRoot)
	hooks := service.NewAgentPushHooks(nil, db, nil, nil)
	req, err := hooks.TenantCreateRequest(ctx, acct.ID, acct, marker, &ds[0])
	require.NoError(t, err)
	tenant := req.GetTenant()
	require.Equal(t, "static", tenant.GetRuntime().GetRuntime())
	require.Len(t, tenant.GetDomains(), 1)
	site := tenant.Domains[0].GetStaticSite()
	require.True(t, site.GetPlaceholder())
	require.Empty(t, site.GetReleaseId())
	require.Equal(t, input.MainDomain, tenant.Domains[0].GetCanonicalName())
	_, err = db.Exec("INSERT INTO cron_jobs (account_id,schedule,command) VALUES ($1,'* * * * *','true')", acct.ID)
	require.ErrorContains(t, err, "not_available_on_static")
	_, err = db.Exec("UPDATE accounts SET runtime_name='php' WHERE id=$1", acct.ID)
	require.ErrorContains(t, err, "static_account_resources")
	limit := service.NewLimitChecker(db)
	require.ErrorContains(t, limit.AddEmailAccount(ctx, &models.EmailAccount{AccountID: acct.ID}), "not_available_on_static")
	require.ErrorContains(t, limit.AddDatabase(ctx, &models.Database{AccountID: acct.ID}), "not_available_on_static")
	ss := staticsite.NewService(db, nil, limit, nil, nil, time.Minute)
	d := &ds[0]
	require.ErrorIs(t, ss.Disable(ctx, d, false), staticsite.ErrStaticAccount)
	require.ErrorIs(t, ss.SetCanonical(ctx, d, "foreign.example.com"), staticsite.ErrInvalidCanonical)
	require.Error(t, ss.AddName(ctx, d, "co.uk"))
	for i := range 10 {
		require.NoError(t, ss.AddName(ctx, d, fmt.Sprintf("a%d.%s.example.com", i, marker)))
	}
	require.ErrorIs(t, ss.AddName(ctx, d, marker+".extra.example.com"), staticsite.ErrTooManyNames)
	alias := "a0." + marker + ".example.com"
	// The agent lists only standalone vhosts. Aliases still reserve their names.
	refs := repo.NewResourceRefRepo(db)
	inventory, err := refs.ListByNode(ctx, n.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, []repo.ResourceRef{
		{AccountID: acct.ID, ResourceType: "tenant", ResourceID: acct.ID.String()},
		{AccountID: acct.ID, ResourceType: "domain", ResourceID: d.Name},
	}, inventory)
	owners, err := refs.Owners(ctx, "domain", alias)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{acct.ID}, owners)
	require.NoError(t, ss.SetCanonical(ctx, d, alias))
	req, err = hooks.TenantCreateRequest(ctx, acct.ID, acct, marker, d)
	require.NoError(t, err)
	require.Len(t, req.GetTenant().Domains[0].Aliases, 10)
	require.Equal(t, alias, req.GetTenant().Domains[0].GetCanonicalName())
	require.NoError(t, ss.RemoveName(ctx, d, alias))
	names, err := ss.Names(ctx, d)
	require.NoError(t, err)
	require.Len(t, names.Names, 9)
	require.Equal(t, d.Name, names.Canonical)
	require.NoError(t, ss.SetCanonical(ctx, d, ""))
	names, err = ss.Names(ctx, d)
	require.NoError(t, err)
	require.Empty(t, names.Canonical)
	errs := make(chan error, 2)
	for _, prefix := range []string{"a.", "b."} {
		go func() {
			errs <- limit.AddDomain(ctx, &models.Domain{AccountID: acct.ID, Type: "addon", Name: prefix + input.MainDomain, Status: "active"})
		}()
	}
	first, second := <-errs, <-errs
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorAs(t, second, new(*service.LimitError))
}
