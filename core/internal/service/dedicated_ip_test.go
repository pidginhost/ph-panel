package service_test

import (
	"context"
	"database/sql"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type dipFixture struct {
	db        *sql.DB
	nodeID    uuid.UUID
	accountID uuid.UUID
	shared    uuid.UUID
	dedicated uuid.UUID
	ips       *repo.NodeIPRepo
}

// newDIPFixture places an account on a shared plan on a fresh node whose
// pool holds the given addresses.
func newDIPFixture(t *testing.T, pool ...string) *dipFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := &dipFixture{db: db, nodeID: seedNode(t, db), ips: repo.NewNodeIPRepo(db)}
	for _, addr := range pool {
		_, err := f.ips.Add(t.Context(), f.nodeID, addr, "")
		require.NoError(t, err)
	}
	f.accountID = seedBandwidthAccountOnNode(t, db, f.nodeID, 0, nil)
	require.NoError(t, db.QueryRow(`SELECT plan_id FROM accounts WHERE id=$1`, f.accountID).Scan(&f.shared))
	plan := &models.Plan{Name: "Dedicated " + uuid.NewString()[:8], DedicatedIP: true}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	f.dedicated = plan.ID
	t.Cleanup(func() {
		_, _ = db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
	})
	return f
}

func (f *dipFixture) held(t *testing.T) []string {
	t.Helper()
	list, err := f.ips.ForAccount(t.Context(), f.accountID, false)
	require.NoError(t, err)
	out := []string{}
	for _, a := range list {
		out = append(out, a.Address)
	}
	sort.Strings(out)
	return out
}

func TestChangeAccountPlanAssignsAndReleasesDedicatedIPs(t *testing.T) {
	f := newDIPFixture(t, "192.0.2.201", "2001:db8:2::201")
	events := service.NewEventDispatcher()
	var mu sync.Mutex
	var seen []service.EventType
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventAccountAddressChanged} {
		events.On(kind, func(_ context.Context, e service.Event) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, e.Type)
		})
	}
	svc := service.NewAccountService(f.db, nil, events)

	_, _, _, err := svc.ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.NoError(t, err)
	require.Equal(t, []string{"192.0.2.201", "2001:db8:2::201"}, f.held(t))
	require.Equal(t, []service.EventType{service.EventAccountUpdated, service.EventAccountAddressChanged}, seen)

	seen = nil
	_, _, _, err = svc.ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.NoError(t, err)
	require.Equal(t, []service.EventType{service.EventAccountUpdated}, seen, "an unchanged set is not an address change")

	seen = nil
	_, _, _, err = svc.ChangeAccountPlan(t.Context(), f.accountID, f.shared)
	require.NoError(t, err)
	require.Empty(t, f.held(t))
	require.Equal(t, []service.EventType{service.EventAccountUpdated, service.EventAccountAddressChanged}, seen)
}

func TestChangeAccountPlanRefusesDedicatedPlanWithoutFreeIPv4(t *testing.T) {
	f := newDIPFixture(t, "2001:db8:2::202")
	_, _, _, err := service.NewAccountService(f.db, nil, service.NewEventDispatcher()).
		ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)
	require.Empty(t, f.held(t), "the IPv6 address is not taken without an IPv4 one")
	var planID uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT plan_id FROM accounts WHERE id=$1`, f.accountID).Scan(&planID))
	require.Equal(t, f.shared, planID)
}

func TestUpdateAccountKeepsDedicatedPlanWithoutFreeAddress(t *testing.T) {
	f := newDIPFixture(t)
	// An account already on the plan with no address, as before pools
	// existed, can still be edited.
	_, err := f.db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, f.accountID, f.dedicated)
	require.NoError(t, err)
	_, err = service.NewAccountService(f.db, nil, service.NewEventDispatcher()).
		UpdateAccount(t.Context(), f.accountID, service.UpdateAccountInput{PlanID: &f.dedicated}, true)
	require.NoError(t, err)
}

func TestPlacerSkipsNodeWithoutFreeDedicatedIP(t *testing.T) {
	f := newDIPFixture(t)
	health := repo.NewNodeHealthRepo(f.db)
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: f.nodeID}))
	placer := service.NewPlacer(f.db, 0)

	picked, err := placer.PickNodeAllowed(t.Context(), &f.shared, []uuid.UUID{f.nodeID})
	require.NoError(t, err)
	require.Equal(t, f.nodeID, picked.ID)

	_, err = placer.PickNodeAllowed(t.Context(), &f.dedicated, []uuid.UUID{f.nodeID})
	require.ErrorIs(t, err, service.ErrNoEligibleNode)

	_, err = f.ips.Add(t.Context(), f.nodeID, "192.0.2.203", "")
	require.NoError(t, err)
	picked, err = placer.PickNodeAllowed(t.Context(), &f.dedicated, []uuid.UUID{f.nodeID})
	require.NoError(t, err)
	require.Equal(t, f.nodeID, picked.ID)
}

func TestCreateAccountOnDedicatedPlan(t *testing.T) {
	f := newDIPFixture(t)
	var resellerID uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT reseller_id FROM accounts WHERE id=$1`, f.accountID).Scan(&resellerID))
	svc := service.NewAccountService(f.db, nil, service.NewEventDispatcher())
	input := func() service.CreateAccountInput {
		name := "dip" + uuid.NewString()[:8]
		return service.CreateAccountInput{
			Username: name, Email: name + "@example.com", Password: "Secret-pass-1234",
			PlanID: &f.dedicated, NodeID: &f.nodeID, ResellerID: resellerID,
		}
	}
	cleanup := func(a *models.Account, u *models.User) {
		t.Cleanup(func() {
			_, _ = f.db.Exec(`DELETE FROM accounts WHERE id=$1`, a.ID)
			_, _ = f.db.Exec(`DELETE FROM users WHERE id=$1`, u.ID)
		})
	}

	_, _, err := svc.CreateAccount(t.Context(), input())
	require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)

	_, err = f.ips.Add(t.Context(), f.nodeID, "192.0.2.204", "")
	require.NoError(t, err)
	account, user, err := svc.CreateAccount(t.Context(), input())
	require.NoError(t, err)
	cleanup(account, user)
	held, err := f.ips.ForAccount(t.Context(), account.ID, false)
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.Equal(t, "192.0.2.204", held[0].Address)
}

func TestTenantCreateRequestCarriesDedicatedAddresses(t *testing.T) {
	f := newDIPFixture(t, "192.0.2.205", "2001:db8:2::205")
	_, err := f.db.Exec(`UPDATE node_ip_addresses SET hostname='mx.example.com' WHERE node_id=$1`, f.nodeID)
	require.NoError(t, err)
	_, _, _, err = service.NewAccountService(f.db, nil, service.NewEventDispatcher()).
		ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.NoError(t, err)
	account, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
	require.NoError(t, err)

	hooks := service.NewAgentPushHooks(nil, f.db, nil, quietLogger())
	req, err := hooks.TenantCreateRequest(t.Context(), f.accountID, account, "dipuser", nil)
	require.NoError(t, err)
	addrs := req.GetTenant().GetAddresses()
	require.NotNil(t, addrs)
	require.Equal(t, []string{"192.0.2.205", "2001:db8:2::205"}, addrs.GetIps())
	require.Equal(t, "mx.example.com", addrs.GetHeloName())
	require.Equal(t, account.MainDomain, addrs.GetDefaultDomain())

	_, _, _, err = service.NewAccountService(f.db, nil, service.NewEventDispatcher()).
		ChangeAccountPlan(t.Context(), f.accountID, f.shared)
	require.NoError(t, err)
	req, err = hooks.TenantCreateRequest(t.Context(), f.accountID, account, "dipuser", nil)
	require.NoError(t, err)
	require.NotNil(t, req.GetTenant().GetAddresses(), "an empty message releases the node's addresses")
	require.Empty(t, req.GetTenant().GetAddresses().GetIps())
}

func TestDedicatedAutoPlacementExhausted(t *testing.T) {
	f := newDIPFixture(t)
	require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{NodeID: f.nodeID}))
	_, _, err := service.NewAccountService(f.db, nil, nil).CreateAccount(t.Context(), service.CreateAccountInput{
		Username: "dip" + uuid.NewString()[:8], PlanID: &f.dedicated, AllowedNodeIDs: []uuid.UUID{f.nodeID},
	})
	require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)
}

func TestDedicatedUnplacedUpgrade(t *testing.T) {
	f := newDIPFixture(t)
	_, err := f.db.Exec("UPDATE accounts SET node_id=NULL WHERE id=$1", f.accountID)
	require.NoError(t, err)
	_, _, _, err = service.NewAccountService(f.db, nil, nil).ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)
}

func TestDedicatedSharedFallbackSkipsIPv6(t *testing.T) {
	f := newDIPFixture(t, "2001:db8:2::212")
	_, err := f.db.Exec("UPDATE accounts SET plan_id=$2 WHERE id=$1", f.accountID, f.dedicated)
	require.NoError(t, err)
	_, _, _, err = service.NewAccountService(f.db, nil, nil).ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.NoError(t, err)
	require.Empty(t, f.held(t))
}

func TestDedicatedMailRequiresPTRForEveryAddress(t *testing.T) {
	f := newDIPFixture(t, "192.0.2.212", "2001:db8:2::213")
	acct, _, _, err := service.NewAccountService(f.db, nil, nil).ChangeAccountPlan(t.Context(), f.accountID, f.dedicated)
	require.NoError(t, err)
	hooks := service.NewAgentPushHooks(nil, f.db, nil, quietLogger())
	for _, tc := range []struct{ v4, v6, want string }{
		{"mx.example.com", "", ""}, {"", "mx.example.com", ""}, {"mx.example.com", "mx6.example.com", ""}, {"mx.example.com", "mx.example.com", "mx.example.com"},
	} {
		_, err = f.db.Exec("UPDATE node_ip_addresses SET hostname=CASE family(address) WHEN 4 THEN $2::text ELSE $3::text END WHERE account_id=$1", f.accountID, tc.v4, tc.v6)
		require.NoError(t, err)
		req, err := hooks.TenantCreateRequest(t.Context(), f.accountID, acct, "dipuser", nil)
		require.NoError(t, err)
		require.Len(t, req.GetTenant().GetAddresses().GetIps(), 2)
		require.Equal(t, tc.want, req.GetTenant().GetAddresses().GetHeloName())
	}
}
