package admin_test

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/auth"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

type dnsClusterStatusView struct {
	Data struct {
		Identity *struct {
			State       string `json:"state"`
			Reason      string `json:"reason"`
			ApprovedPin []byte `json:"approved_pin"`
			PendingPin  []byte `json:"pending_pin"`
			ReportedPin []byte `json:"reported_pin"`
			KnotVersion string `json:"knot_version"`
		} `json:"identity"`
		Prerequisites struct {
			Met     bool     `json:"met"`
			Reasons []string `json:"reasons"`
		} `json:"prerequisites"`
	} `json:"data"`
}

func dnsIdentityPin(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func reportDNSIdentity(t *testing.T, db *sql.DB, nodeID uuid.UUID, pin []byte) {
	t.Helper()
	_, err := repo.NewNodeDNSIdentityRepo(db).ReplaceFromHeartbeat(t.Context(), nodeID, &panelv1.DNSClusterIdentity{
		TlsPin: pin, KnotVersion: "3.4.6", KnotTls: true, CsmTcpInAllow: true, CsmFirewallActive: true,
		CsmIpv6Filtering: true, State: panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_STANDALONE,
	})
	require.NoError(t, err)
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, ReceivedAt: time.Now(), AgentVersion: "v1.2.0", Capabilities: []string{"dns_cluster_v1"},
	}))
}

func getDNSClusterStatus(t *testing.T, router http.Handler, token string, nodeID uuid.UUID) dnsClusterStatusView {
	t.Helper()
	rec := doJSON(t, router, http.MethodGet, "/nodes/"+nodeID.String()+"/dns-cluster", token, nil)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var view dnsClusterStatusView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	return view
}

func TestAdminNodeDNSClusterStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	n := createNSNode(t, db, "192.0.2.81", "")

	// Nothing reported yet.
	view := getDNSClusterStatus(t, router, token, n.ID)
	assert.Nil(t, view.Data.Identity)
	assert.False(t, view.Data.Prerequisites.Met)
	assert.Contains(t, view.Data.Prerequisites.Reasons, "no DNS cluster identity reported")

	reportDNSIdentity(t, db, n.ID, dnsIdentityPin(1))
	view = getDNSClusterStatus(t, router, token, n.ID)
	require.NotNil(t, view.Data.Identity)
	assert.Equal(t, models.DNSIdentityStateStandalone, view.Data.Identity.State)
	assert.Equal(t, dnsIdentityPin(1), view.Data.Identity.ApprovedPin)
	assert.True(t, view.Data.Prerequisites.Met, "reasons: %v", view.Data.Prerequisites.Reasons)
	assert.Empty(t, view.Data.Prerequisites.Reasons)

	rec := doJSON(t, router, http.MethodGet, "/nodes/"+uuid.NewString()+"/dns-cluster", token, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = doJSON(t, router, http.MethodGet, "/nodes/not-a-uuid/dns-cluster", token, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestAdminNodeDNSClusterApprovePin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	n := createNSNode(t, db, "192.0.2.82", "")
	path := "/nodes/" + n.ID.String() + "/dns-cluster/approve-pin"
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node_dns_pin' AND resource_id = $1`, n.ID.String())
	})

	// Nothing pending.
	reportDNSIdentity(t, db, n.ID, dnsIdentityPin(1))
	rec := doJSON(t, router, http.MethodPost, path, token, map[string]string{"pin": base64.StdEncoding.EncodeToString(dnsIdentityPin(1))})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "dns_pin_not_pending", errorCode(t, rec))

	reportDNSIdentity(t, db, n.ID, dnsIdentityPin(2))
	view := getDNSClusterStatus(t, router, token, n.ID)
	require.NotNil(t, view.Data.Identity)
	assert.Equal(t, dnsIdentityPin(2), view.Data.Identity.PendingPin)
	assert.False(t, view.Data.Prerequisites.Met)

	// Malformed expectations.
	for _, body := range []any{
		map[string]string{"pin": "not base64!"},
		map[string]string{"pin": base64.StdEncoding.EncodeToString([]byte("short"))},
		map[string]string{},
	} {
		rec = doJSON(t, router, http.MethodPost, path, token, body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, "body %v: %s", body, rec.Body.String())
	}

	// Stale expectation: the operator saw a pin that is no longer pending.
	rec = doJSON(t, router, http.MethodPost, path, token, map[string]string{"pin": base64.StdEncoding.EncodeToString(dnsIdentityPin(9))})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "dns_pin_not_pending", errorCode(t, rec))

	// Someone who is not an admin cannot approve.
	user := &models.User{
		Email: "dnspin-" + uuid.NewString()[:8] + "@test.local", Username: "dnspin-" + uuid.NewString()[:8],
		PasswordHash: "x", Role: models.RoleReseller, DisplayName: "Reseller", Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), user))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, user.ID) })
	resellerToken, err := auth.GenerateAccessToken("test-secret", 15*time.Minute, user.ID, user.Email, user.Username, models.RoleReseller, 0)
	require.NoError(t, err)
	rec = doJSON(t, router, http.MethodPost, path, resellerToken, map[string]string{"pin": base64.StdEncoding.EncodeToString(dnsIdentityPin(2))})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = doJSON(t, router, http.MethodGet, "/nodes/"+n.ID.String()+"/dns-cluster", resellerToken, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = doJSON(t, router, http.MethodPost, path, token, map[string]string{"pin": base64.StdEncoding.EncodeToString(dnsIdentityPin(2))})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var approved dnsClusterStatusView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &approved))
	require.NotNil(t, approved.Data.Identity)
	assert.Equal(t, dnsIdentityPin(2), approved.Data.Identity.ApprovedPin)
	assert.Nil(t, approved.Data.Identity.PendingPin)
	assert.True(t, approved.Data.Prerequisites.Met, "reasons: %v", approved.Data.Prerequisites.Reasons)

	var userID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT user_id FROM audit_logs
		WHERE resource_type = 'node_dns_pin' AND resource_id = $1`, n.ID.String()).Scan(&userID))
	assert.Equal(t, ownerID, userID)

	rec = doJSON(t, router, http.MethodPost, "/nodes/"+uuid.NewString()+"/dns-cluster/approve-pin", token,
		map[string]string{"pin": base64.StdEncoding.EncodeToString(dnsIdentityPin(2))})
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
