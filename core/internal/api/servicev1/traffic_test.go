package servicev1

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestTrafficReadScope(t *testing.T) {
	f := newProviderFixture(t, true)
	id := f.ensure(t, "meterone", "buyer", 2)
	f.ensure(t, "metertwo", "other", 2)
	f.call(t, "PUT", "/accounts/meterone/sites/"+f.domain, "{}", 200)
	f.call(t, "PUT", "/accounts/meterone/sites/"+f.domain+"/names/www."+f.domain, "", 200)
	month := time.Now().UTC().Format("2006-01")
	_, err := f.db.Exec(`INSERT INTO account_traffic(account_id,month,used_bytes,sites) VALUES($1,$2,123,jsonb_build_object('gone.example',100,$3::text,13,'www.'||$3::text,10))`, id, month, f.domain)
	require.NoError(t, err)
	a := siteJSON(t, f.call(t, "GET", "/accounts/meterone", "", 200))
	require.Equal(t, []any{map[string]any{"month": month, "bytes": float64(123), "sites": map[string]any{f.domain: float64(23)}}}, a["traffic"])
	require.Empty(t, siteJSON(t, f.call(t, "GET", "/accounts/metertwo", "", 200))["traffic"])
}

func TestTrafficPlanLifecycle(t *testing.T) {
	f := newProviderFixture(t, true)
	ctx := t.Context()
	owner := f.client.OwnerID
	grant := func(name string, sites int, disk, traffic int64) uuid.UUID {
		p := &models.Plan{Name: name + "-" + f.node.Name, Kind: "static", CreatedBy: &owner, MaxDomains: sites, DiskSpaceMB: disk, BandwidthMB: traffic}
		require.NoError(t, repo.NewPlanRepo(f.db).Create(ctx, p))
		_, err := f.db.Exec("INSERT INTO service_client_plans(client_id,plan_id) VALUES($1,$2)", f.client.ID, p.ID)
		require.NoError(t, err)
		return p.ID
	}
	plus, pro := grant("plus", 15, 2048, 51200), grant("pro", 40, 5120, 102400)
	id := f.ensure(t, "launch", "buyer", 5)
	path := "/accounts/launch"
	for _, domain := range []string{f.domain, "second." + f.domain} {
		f.call(t, "PUT", path+"/sites/"+domain, "{}", 200)
	}
	change := func(plan uuid.UUID, sites, disk, traffic int) {
		f.call(t, "PUT", path+"/limits", fmt.Sprintf(`{"plan_id":"%s","sites":%d,"disk_mb":%d,"bandwidth_mb":%d}`, plan, sites, disk, traffic), 202)
	}
	check := func(plan uuid.UUID, state string) {
		view := siteJSON(t, f.call(t, "GET", path, "", 200))
		require.Equal(t, plan.String(), view["plan_id"])
		require.Equal(t, state, view["state"])
		require.Equal(t, float64(2), view["usage"].(map[string]any)["sites"])
		if state == "suspended" {
			require.Equal(t, "bandwidth", view["suspension"])
		} else {
			require.Nil(t, view["suspension"])
		}
	}
	change(f.client.PlanID, 5, 512, 10240)
	writer := service.NewBandwidthEnforcingUsageWriter(f.db, service.NewEventDispatcher(), nil)
	month := time.Now().UTC().Format("2006-01")
	report := func(n int64) {
		require.NoError(t, writer.UpdateTraffic(ctx, f.node.ID, id, models.Traffic{Month: month, Bytes: n, Sites: map[string]int64{f.domain: n}}))
	}
	report(10 << 30)
	check(f.client.PlanID, "active")
	report(10<<30 + 1)
	check(f.client.PlanID, "suspended")
	change(plus, 15, 2048, 51200)
	check(plus, "active")
	report(50<<30 + 1)
	check(plus, "suspended")
	change(pro, 40, 5120, 102400)
	check(pro, "active")
	report(100<<30 + 1)
	check(pro, "suspended")
	// Move this synthetic reading to last month to exercise the first report after reset.
	first, err := time.Parse("2006-01", month)
	require.NoError(t, err)
	_, err = f.db.Exec("UPDATE account_traffic SET month=$1 WHERE account_id=$2 AND month=$3", first.AddDate(0, -1, 0).Format("2006-01"), id, month)
	require.NoError(t, err)
	report(0)
	check(pro, "active")
	change(plus, 15, 2048, 51200)
	check(plus, "active")
	change(f.client.PlanID, 5, 512, 10240)
	check(f.client.PlanID, "active")
}
