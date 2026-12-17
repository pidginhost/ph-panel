package servicev1

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDirectProviderMultiplePlans(t *testing.T) {
	f := newProviderFixture(t, true)
	other := newSiteFixture(t)
	owner := f.client.OwnerID
	starter := f.client.PlanID.String()
	pro := &models.Plan{Name: "pro-" + f.node.Name, Kind: "static", CreatedBy: &owner, MaxDomains: 10, DiskSpaceMB: 2048, BandwidthMB: 20480}
	require.NoError(t, repo.NewPlanRepo(f.db).Create(t.Context(), pro))
	list := func() string { return f.call(t, "GET", "/plans", "", 200).Body.String() }
	require.Contains(t, list(), starter)
	require.NotContains(t, list(), pro.ID.String())
	create := func(ref string, plan uuid.UUID, status int) {
		f.call(t, "PUT", "/accounts/"+ref, fmt.Sprintf(`{"plan_id":"%s","owner":"buyer","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`, plan), status)
	}
	create("noaccess", pro.ID, 422)
	create("foreign", other.client.PlanID, 422)
	other.call(t, "PUT", "/accounts/cross", fmt.Sprintf(`{"plan_id":"%s","owner":"buyer","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`, pro.ID), 422)
	_, err := f.db.Exec("INSERT INTO service_client_plans(client_id,plan_id) VALUES($1,$2)", f.client.ID, pro.ID)
	require.NoError(t, err)
	require.Contains(t, list(), pro.ID.String())
	require.NotContains(t, other.call(t, "GET", "/plans", "", 200).Body.String(), pro.ID.String())
	create("basic", f.client.PlanID, 202)
	create("large", pro.ID, 202)
	get := func(ref string) map[string]any { return siteJSON(t, f.call(t, "GET", "/accounts/"+ref, "", 200)) }
	require.Equal(t, starter, get("basic")["plan_id"])
	require.Equal(t, pro.ID.String(), get("large")["plan_id"])
	require.Equal(t, starter, get("large")["default_plan_id"])
	var initial uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT u.plan_id FROM users u JOIN accounts a ON a.user_id=u.id JOIN service_accounts s ON s.account_id=a.id WHERE s.client_id=$1 AND s.ref='large'`, f.client.ID).Scan(&initial))
	require.Equal(t, pro.ID, initial)
	change := func(plan uuid.UUID, sites, status int) {
		f.call(t, "PUT", "/accounts/basic/limits", fmt.Sprintf(`{"plan_id":"%s","sites":%d,"disk_mb":512,"bandwidth_mb":5000}`, plan, sites), status)
	}
	change(pro.ID, 11, 422)
	change(other.client.PlanID, 2, 422)
	require.Equal(t, starter, get("basic")["plan_id"])
	change(pro.ID, 8, 202)
	require.Equal(t, pro.ID.String(), get("basic")["plan_id"])
	var a, u uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT a.plan_id,u.plan_id FROM accounts a JOIN users u ON a.user_id=u.id JOIN service_accounts s ON s.account_id=a.id WHERE s.client_id=$1 AND s.ref='basic'`, f.client.ID).Scan(&a, &u))
	require.Equal(t, pro.ID, a)
	require.Equal(t, a, u)
	f.call(t, "PUT", "/accounts/basic/limits", `{"sites":7,"disk_mb":512,"bandwidth_mb":5000}`, 202)
	require.Equal(t, pro.ID.String(), get("basic")["plan_id"])
	change(f.client.PlanID, 8, 422)
	change(f.client.PlanID, 2, 202)
	require.Equal(t, starter, get("basic")["plan_id"])
	require.Equal(t, pro.ID.String(), get("large")["plan_id"])
}
