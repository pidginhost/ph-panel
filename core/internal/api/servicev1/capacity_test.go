package servicev1

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBillingCapacity(t *testing.T) {
	f := newProviderFixture(t, true)
	const body = `{"limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`
	const check = "/capacity"
	f.call(t, "POST", check, body, 503)
	h := &models.NodeHealth{NodeID: f.node.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}, Storage: []models.StorageVolume{
		{Roles: []string{"homes", "system", "uploads"}, AvailableBytes: 5 << 30, FreeInodes: 200000},
		{Roles: []string{"releases"}, AvailableBytes: 2560 << 20, FreeInodes: 200000},
	}}
	save := func() { require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), h)) }
	save()
	require.JSONEq(t, `{"available":true}`, f.call(t, "POST", check, body, 200).Body.String())
	f.call(t, "POST", check, `{"plan_id":"00000000-1111-2222-3333-0123456789ab","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`, 422)
	f.call(t, "POST", check, `{"limits":{"sites":2,"disk_mb":1025,"bandwidth_mb":5000}}`, 422)
	f.call(t, "POST", check, `{"ref":"other","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`, 404)
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM service_accounts WHERE client_id=$1", f.client.ID).Scan(&count))
	require.Zero(t, count)
	h.Storage[1].AvailableBytes--
	save()
	f.call(t, "POST", check, body, 503)
	h.Storage[1].AvailableBytes++
	h.Storage[1].Unavailable = true
	save()
	f.call(t, "POST", check, body, 503)
	h.Storage[1].Unavailable = false
	save()
	_, err := f.db.Exec("UPDATE node_health SET storage_observed_at=now()-interval '10 minutes' WHERE node_id=$1", f.node.ID)
	require.NoError(t, err)
	f.call(t, "POST", check, body, 503)
	save()
	f.call(t, "PUT", "/accounts/mine", `{"owner":"buyer","limits":{"sites":1,"disk_mb":128,"bandwidth_mb":100}}`, 202)
	_, err = f.db.Exec("UPDATE nodes SET max_accounts=1 WHERE id=$1", f.node.ID)
	require.NoError(t, err)
	f.call(t, "POST", check, body, 503)
	f.call(t, "POST", check, `{"ref":"mine","limits":{"sites":2,"disk_mb":512,"bandwidth_mb":5000}}`, 200)
}

func TestStaticOrderPressure(t *testing.T) {
	f := newProviderFixture(t, true)
	const ask = `{"limits":{"sites":1,"disk_mb":128,"bandwidth_mb":100}}`
	const order = `{"owner":"buyer","limits":{"sites":1,"disk_mb":128,"bandwidth_mb":100}}`
	h := &models.NodeHealth{NodeID: f.node.ID, Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}, Storage: []models.StorageVolume{
		{Roles: []string{"system", "uploads"}, AvailableBytes: 5 << 30, FreeInodes: 500},
		{Roles: []string{"homes"}, AvailableBytes: 5 << 30, FreeInodes: 500},
		{Roles: []string{"releases"}, AvailableBytes: 5 << 30, FreeInodes: 500},
	}}
	save := func() {
		h.ReceivedAt = time.Now()
		require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), h))
	}
	save()
	f.call(t, "PUT", "/accounts/current", order, 202)
	for i := range h.Storage {
		v := &h.Storage[i]
		v.UsedBytes = (95 << 30) - 1
		save()
		f.call(t, "POST", "/capacity", ask, 200)
		v.UsedBytes++
		save()
		require.Contains(t, f.call(t, "POST", "/capacity", ask, 503).Body.String(), "no_capacity")
		f.call(t, "PUT", "/accounts/new", order, 503)
		f.call(t, "PUT", "/accounts/current", order, 202)
		f.call(t, "POST", "/capacity", `{"ref":"current","limits":{"sites":2,"disk_mb":256,"bandwidth_mb":500}}`, 200)
		// A larger volume alone must unblock sales without clearing alerts.
		v.AvailableBytes += 1 << 30
		save()
		f.call(t, "POST", "/capacity", ask, 200)
		v.UsedBytes = 0
		v.UsedInodes = 9500
		save()
		f.call(t, "POST", "/capacity", ask, 503)
		v.UsedInodes = 0
	}
	save()
	f.call(t, "POST", "/capacity", ask, 200)
	f.call(t, "PUT", "/accounts/new", order, 202)
}

func TestManagedReleaseCapacityForSelectedPlan(t *testing.T) {
	f := newProviderFixture(t, true)
	owner := f.client.OwnerID
	plan := &models.Plan{Name: "max-" + f.node.Name, Kind: "static", CreatedBy: &owner, MaxDomains: 1000, DiskSpaceMB: 15360, BandwidthMB: 512000}
	require.NoError(t, repo.NewPlanRepo(f.db).Create(t.Context(), plan))
	_, err := f.db.Exec("INSERT INTO service_client_plans(client_id,plan_id) VALUES($1,$2)", f.client.ID, plan.ID)
	require.NoError(t, err)
	body := `{"plan_id":"` + plan.ID.String() + `","limits":{"sites":1000,"disk_mb":15360,"bandwidth_mb":512000}}`
	h := &models.NodeHealth{NodeID: f.node.ID, Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}, Storage: []models.StorageVolume{
		{Roles: []string{"system", "uploads"}, AvailableBytes: 30 << 30, FreeInodes: 500000},
		{Roles: []string{"homes"}, AvailableBytes: 59 << 30, FreeInodes: 500000},
		{Roles: []string{"releases"}, FreeInodes: 500000},
	}}
	for _, tc := range []struct {
		free   uint64
		status int
	}{{40292626432, 200}, {34048 << 20, 200}, {(34048 << 20) - 1, 503}} {
		h.ReceivedAt = time.Now()
		h.Storage[2].AvailableBytes = tc.free
		require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), h))
		f.call(t, "POST", "/capacity", body, tc.status)
	}
}
