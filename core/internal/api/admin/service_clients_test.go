package admin_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
)

func TestServiceClientOwnerManagement(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	r, db, owner, _, audit := setupTestRouterWith(t, nil)
	ctx := t.Context()
	marker := "r" + uuid.NewString()[:8]
	u := &models.User{Username: marker, Email: marker + "@example.invalid", PasswordHash: "x", Role: "reseller", Status: "active"}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, u))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM users WHERE id=$1", u.ID); require.NoError(t, err) })
	p := &models.Plan{Name: marker, Kind: "static", CreatedBy: &u.ID}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", p.ID); require.NoError(t, err) })
	reseller, err := auth.GenerateAccessToken("test-secret", time.Minute, u.ID, u.Email, u.Username, string(u.Role), 0)
	require.NoError(t, err)
	ownerKey := ownerToken(t, owner)
	path := "/service-clients"
	call := func(method, path, key string, body any, status int) []byte {
		t.Helper()
		rec := doJSON(t, r, method, path, key, body)
		require.Equal(t, status, rec.Code, "%s %s", method, path)
		if status == 200 || status == 201 {
			var response struct {
				Data json.RawMessage `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
			require.NotEmpty(t, response.Data)
			return response.Data
		}
		return rec.Body.Bytes()
	}
	call("GET", path, reseller, nil, 403)
	node := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.21", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static"}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	t.Cleanup(func() { _, e := db.Exec("DELETE FROM nodes WHERE id=$1", node.ID); require.NoError(t, e) })
	own := &models.Plan{Name: marker + "-owner", Kind: "static", CreatedBy: &owner, MaxDomains: 1, DiskSpaceMB: 50, BandwidthMB: 100}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, own))
	t.Cleanup(func() { _, e := db.Exec("DELETE FROM plans WHERE id=$1", own.ID); require.NoError(t, e) })
	direct := map[string]any{"name": marker + "-direct", "node_id": node.ID, "plan_id": own.ID}
	call("POST", path, reseller, direct, 403)
	var directClient models.ServiceClient
	require.NoError(t, json.Unmarshal(call("POST", path, ownerKey, direct, 201), &directClient))
	t.Cleanup(func() {
		_, e := db.Exec("DELETE FROM service_clients WHERE id=$1", directClient.ID)
		require.NoError(t, e)
	})
	require.Equal(t, uuid.Nil, directClient.ResellerID)
	require.Equal(t, owner, directClient.OwnerID)
	require.Equal(t, node.ID, directClient.NodeID)
	extra := &models.Plan{Name: marker + "-extra", Kind: "static", CreatedBy: &owner, MaxDomains: 2}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, extra))
	t.Cleanup(func() { _, e := db.Exec("DELETE FROM plans WHERE id=$1", extra.ID); require.NoError(t, e) })
	endpoint := path + "/" + directClient.ID.String()
	call("PATCH", endpoint, ownerKey, map[string]any{"additional_plan_ids": []uuid.UUID{p.ID}}, 422)
	call("PATCH", endpoint, ownerKey, map[string]any{"additional_plan_ids": []uuid.UUID{extra.ID}}, 204)
	require.Contains(t, string(call("GET", path, ownerKey, nil, 200)), extra.ID.String())
	call("PATCH", endpoint, ownerKey, map[string]any{"additional_plan_ids": []uuid.UUID{}}, 204)
	require.NotContains(t, string(call("GET", path, ownerKey, nil, 200)), extra.ID.String())
	direct["node_id"] = uuid.New()
	call("POST", path, ownerKey, direct, 422)
	direct["node_id"] = node.ID
	require.Contains(t, string(call("GET", path, ownerKey, nil, 200)), node.ID.String())
	direct["plan_id"] = p.ID
	call("POST", path, ownerKey, direct, 422)
	direct["reseller_id"] = u.ID
	call("POST", path, ownerKey, direct, 422)
	body := map[string]any{"name": marker, "reseller_id": u.ID, "plan_id": p.ID}
	call("POST", path, reseller, body, 403)
	var c models.ServiceClient
	require.NoError(t, json.Unmarshal(call("POST", path, ownerKey, body, 201), &c))
	require.NotEqual(t, uuid.Nil, c.ID)
	client := path + "/" + c.ID.String()
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM service_clients WHERE id=$1", c.ID); require.NoError(t, err) })
	credentials := client + "/credentials"
	allow := map[string]any{"allowed_cidrs": []string{"192.0.2.1"}}
	call("POST", credentials, reseller, allow, 403)
	var result struct {
		Credential models.ServiceCredential `json:"credential"`
		Secret     string                   `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(call("POST", credentials, ownerKey, allow, 201), &result))
	require.Len(t, result.Secret, 48)
	require.NotContains(t, string(call("GET", path, ownerKey, nil, 200)), result.Secret)
	call("PATCH", client, ownerKey, map[string]bool{"paused": true}, 204)
	call("DELETE", credentials+"/"+result.Credential.ID.String(), ownerKey, nil, 204)
	var paused, revoked bool
	require.NoError(t, db.QueryRow("SELECT c.paused,k.revoked_at IS NOT NULL FROM service_clients c JOIN service_credentials k ON k.client_id=c.id WHERE k.id=$1", result.Credential.ID).Scan(&paused, &revoked))
	require.True(t, paused)
	require.True(t, revoked)
	call("DELETE", client, ownerKey, nil, 204)
	audit.Flush()
}

func TestServiceClientManagedAccountOwnerEdits(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	r, db, owner, _, audit := setupTestRouterWith(t, nil)
	ctx := t.Context()
	marker := "r" + uuid.NewString()[:8]
	n := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.21", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 1}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, n))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM nodes WHERE id=$1", n.ID); require.NoError(t, err) })
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}}))
	u := &models.User{Username: marker, Email: marker + "@example.invalid", PasswordHash: "x", Role: "reseller", Status: "active", AllowedNodeIDs: []string{n.ID.String()}}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, u))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM users WHERE id=$1", u.ID); require.NoError(t, err) })
	p := &models.Plan{Name: marker, Kind: "static", CreatedBy: &u.ID}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", p.ID); require.NoError(t, err) })
	c, err := (serviceaccess.Management{DB: db}).Create(ctx, marker, u.ID, p.ID)
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM service_accounts WHERE client_id=$1", "DELETE FROM service_clients WHERE id=$1"} {
			_, err := db.Exec(q, c.ID)
			require.NoError(t, err)
		}
		for _, q := range []string{"DELETE FROM accounts WHERE reseller_id=$1", "DELETE FROM users WHERE parent_id=$1"} {
			_, err := db.Exec(q, u.ID)
			require.NoError(t, err)
		}
	})
	svc := serviceaccess.Accounts{DB: db}
	limits := serviceaccess.Limits{Sites: 2, DiskMB: 40, BandwidthMB: 300}
	v, _, err := svc.Ensure(ctx, c, "ref", "user", limits)
	require.NoError(t, err)
	path := "/accounts/" + v.ID.String()
	token := ownerToken(t, owner)
	for _, tc := range []struct {
		body map[string]any
		code int
	}{
		{map[string]any{"status": "deleted"}, 422},
		{map[string]any{"override_disk_space_mb": nil}, 409},
		{map[string]any{"override_bandwidth_mb": 0}, 409},
		{map[string]any{"override_max_domains": 1}, 409},
		{map[string]any{"status": "suspended", "override_max_domains": 2}, 200},
	} {
		got := doJSON(t, r, "PUT", path, token, tc.body)
		require.Equal(t, tc.code, got.Code, "%v", tc.body)
	}
	require.Equal(t, 409, doJSON(t, r, "DELETE", path, token, nil).Code)
	audit.Flush()
	item, err := svc.Get(ctx, c, "ref")
	require.NoError(t, err)
	require.Equal(t, limits, item.Limits)
	require.NotNil(t, item.Suspension)
	require.Equal(t, "owner", *item.Suspension)
}
