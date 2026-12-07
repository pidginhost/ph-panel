package admin_test

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestDNSClusterHealthReportsDNSNodeAgentErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	_, cleanup := seedFleetNode(t, db, func(n *models.Node) {
		n.DNSEnabled = true
		n.AgentURL = ""
	})
	defer cleanup()

	req := httptest.NewRequest("GET", "/dns/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code, w.Body.String())
	var got admin.DNSClusterHealthResponse
	decodeData(t, w.Body.Bytes(), &got)
	require.NotEmpty(t, got.CheckedAt)
	require.Len(t, got.Nodes, 1)
	require.Equal(t, "error", got.Nodes[0].Status)
	require.Equal(t, "agent_url_missing", got.Nodes[0].Error)
	require.Empty(t, got.Nodes[0].Zones)
}

func TestDNSPromoteZoneRequiresACL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	body := `{"node_id":"` + uuid.NewString() + `","zone":"example.com","notify_remotes":["secondary-ns2"]}`
	req := httptest.NewRequest("POST", "/dns/promote", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 400, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "dns_acl_required")
}

func TestDNSPromoteZoneRejectsNonDNSNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) {
		n.DNSEnabled = false
	})
	defer cleanup()

	body := `{"node_id":"` + nodeID.String() + `","zone":"example.com","notify_remotes":["secondary-ns2"],"acl":"transfer-acl"}`
	req := httptest.NewRequest("POST", "/dns/promote", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 409, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "dns_node_not_enabled")
}

func TestDNSSECStatusAgentUnreachableReturns502(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) {
		n.DNSEnabled = true
		n.AgentURL = "https://127.0.0.1:9443"
	})
	defer cleanup()

	req := httptest.NewRequest("GET", "/dns/dnssec?node_id="+nodeID.String()+"&zone=example.com", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// NewHandler always builds an apply pusher, so the no-pusher 503 guard
	// in resolveDNSActionTarget is unreachable through normal construction.
	// The reachable failure for a DNS-enabled node whose agent is down is a
	// 502 from the gRPC dial; assert that real path.
	require.Equal(t, 502, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "dnssec_status_failed")
}

func TestSetDNSSECRejectsInvalidPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	body := `{"node_id":"` + uuid.NewString() + `","zone":"example.com","enabled":true,"policy":"bad]policy"}`
	req := httptest.NewRequest("PUT", "/dns/dnssec", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 400, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_dnssec_policy")
}

func TestRotateDNSSECRejectsInvalidKeyType(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	body := `{"node_id":"` + uuid.NewString() + `","zone":"example.com","key_type":"all"}`
	req := httptest.NewRequest("POST", "/dns/dnssec/rollover", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 400, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_dnssec_key_type")
}

// The DNS health endpoint reads the persisted poll results: each copy's
// state with when it was checked, the last successful sample, remaining
// expiry and the node's last apply result. It calls no agent.
func TestDNSClusterHealthReturnsPersistedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) { n.DNSEnabled = true })
	defer cleanup()
	// A live agent that reports itself ready: an unreachable or failing one
	// would be an error whatever its zones say.
	_, err := db.Exec(`INSERT INTO node_health (node_id, received_at, agent_version, capabilities) VALUES ($1, NOW(), '1.2.0', '{}')`, nodeID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO node_dns_identity (node_id, state) VALUES ($1, 'ready')`, nodeID)
	require.NoError(t, err)
	zone := "health-" + uuid.NewString()[:8] + ".example.com"
	_, err = db.Exec(`INSERT INTO dns_cluster_zone_health (node_id, zone, state, serial, primary_serial, expires_in,
		last_ok_serial, last_ok_expires_in, last_ok_at, last_apply_generation, last_apply_state, reason, first_lag_at, checked_at)
		VALUES ($1, $2, 'behind', 1, 2, 3600, 1, 7200, NOW() - interval '10 minutes', 4, 'applied',
		        'serial 1 is behind the primary''s 2', NOW() - interval '1 minute', NOW())`, nodeID, zone)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO dns_cluster_node_state (node_id, desired_generation, desired_digest, desired_request_enc,
		applied_generation, last_state, last_reason) VALUES ($1, 4, $2, '\x00', 4, 'applied', '')`, nodeID, bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/dns/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())

	var got struct {
		CheckedAt  string `json:"checked_at"`
		LastPollAt any    `json:"last_poll_at"`
		Nodes      []struct {
			Node             models.Node      `json:"node"`
			Status           string           `json:"status"`
			Error            string           `json:"error"`
			Apply            map[string]any   `json:"apply"`
			PendingDeletions []map[string]any `json:"pending_deletions"`
			Zones            []map[string]any `json:"zones"`
		} `json:"nodes"`
		Publications []map[string]any `json:"publications"`
	}
	decodeData(t, w.Body.Bytes(), &got)
	require.NotEmpty(t, got.CheckedAt)
	require.Len(t, got.Nodes, 1)
	n := got.Nodes[0]
	assert.Equal(t, nodeID, n.Node.ID)
	assert.Equal(t, "degraded", n.Status)
	assert.Equal(t, "zone "+zone+" behind on this node", n.Error)
	assert.Equal(t, "applied", n.Apply["state"])
	assert.EqualValues(t, 4, n.Apply["applied_generation"])
	assert.NotNil(t, n.PendingDeletions)
	require.Len(t, n.Zones, 1)
	z := n.Zones[0]
	assert.Equal(t, zone, z["zone"])
	assert.Equal(t, "behind", z["state"])
	assert.EqualValues(t, 1, z["serial"])
	assert.EqualValues(t, 2, z["primary_serial"])
	assert.EqualValues(t, 3600, z["expires_in"])
	assert.EqualValues(t, 1, z["last_ok_serial"])
	assert.EqualValues(t, 7200, z["last_ok_expires_in"])
	assert.NotEmpty(t, z["last_ok_at"])
	assert.NotEmpty(t, z["first_lag_at"])
	assert.NotEmpty(t, z["checked_at"])
	assert.EqualValues(t, 4, z["last_apply_generation"])
	assert.Equal(t, "applied", z["last_apply_state"])
	assert.Equal(t, "serial 1 is behind the primary's 2", z["reason"])
	assert.Equal(t, "slave", z["type"])
	assert.NotNil(t, got.Publications)
}

// A DNS cluster node's health status follows what its agent reports and
// whether the panel still hears from it, worst first, with the reason. A
// node outside the cluster is judged by its heartbeat and zones.
func TestDNSClusterHealthReflectsAgentState(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name        string
		participant bool
		state       string
		reason      string
		heartbeat   string // interval ago, "" for none
		wantStatus  string
		wantError   string
	}{
		{"ready", true, "ready", "", "1 second", "empty", ""},
		{"degraded", true, "degraded", "csm service not active", "1 second", "degraded", "csm service not active"},
		{"configuring", true, "configuring", "verifying dns cluster state", "1 second", "configuring", "verifying dns cluster state"},
		{"blocked", true, "blocked", "csm firewall.tcp_in_allow.v1 not installed", "1 second", "error", "csm firewall.tcp_in_allow.v1 not installed"},
		{"prerequisites missing", true, "prerequisites_missing", "no transfer identity", "1 second", "error", "no transfer identity"},
		{"unavailable without reason", true, "unavailable", "", "1 second", "error", "agent reports unavailable"},
		{"stale heartbeat", true, "ready", "", "10 minutes", "error", "agent heartbeat is stale"},
		{"never heard from", true, "ready", "", "", "error", "agent heartbeat is stale"},
		{"stale beats degraded", true, "degraded", "csm service not active", "10 minutes", "error", "agent heartbeat is stale"},
		{"outside the cluster", false, "prerequisites_missing", "no transfer identity", "1 second", "empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, db, ownerID := setupTestRouter(t)
			token := ownerToken(t, ownerID)
			nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) { n.DNSEnabled = true })
			defer cleanup()
			if tc.heartbeat != "" {
				_, err := db.Exec(`INSERT INTO node_health (node_id, received_at, agent_version, capabilities)
					VALUES ($1, NOW() - $2::interval, '1.2.0', '{}')`, nodeID, tc.heartbeat)
				require.NoError(t, err)
			}
			_, err := db.Exec(`INSERT INTO node_dns_identity (node_id, state, reason) VALUES ($1, $2, $3)`, nodeID, tc.state, tc.reason)
			require.NoError(t, err)
			if tc.participant {
				_, err = db.Exec(`INSERT INTO dns_cluster_node_state (node_id, desired_generation, desired_digest, desired_request_enc,
					applied_generation, last_state, last_reason) VALUES ($1, 4, $2, '\x00', 4, 'applied', '')`, nodeID, bytes.Repeat([]byte{1}, 32))
				require.NoError(t, err)
			}

			req := httptest.NewRequest("GET", "/dns/health", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code, w.Body.String())
			var got admin.DNSClusterHealthResponse
			decodeData(t, w.Body.Bytes(), &got)
			require.Len(t, got.Nodes, 1)
			assert.Equal(t, tc.wantStatus, got.Nodes[0].Status)
			assert.Equal(t, tc.wantError, got.Nodes[0].Error)
		})
	}
}

func TestDNSClusterHealthIdleAndStaleIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name       string
		applyState string
		generation int64
		identity   string
		reportAge  string
		wantStatus string
		wantError  string
	}{
		{"never enrolled", "idle", 0, "prerequisites_missing", "1 second", "empty", ""},
		{"old standalone agent", "idle", 0, "", "", "empty", ""},
		{"idle retained generation", "idle", 4, "prerequisites_missing", "1 second", "empty", ""},
		{"stale ready report", "applied", 4, "ready", "10 minutes", "error", "DNS identity report is stale"},
		{"stale degraded report", "applied", 4, "degraded", "10 minutes", "error", "DNS identity report is stale"},
		{"missing cluster identity", "applied", 4, "", "", "error", "no DNS cluster identity reported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, db, ownerID := setupTestRouter(t)
			nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) { n.DNSEnabled = true })
			defer cleanup()
			_, err := db.Exec(`INSERT INTO node_health (node_id, received_at) VALUES ($1, NOW())`, nodeID)
			require.NoError(t, err)
			if tc.identity != "" {
				_, err = db.Exec(`INSERT INTO node_dns_identity (node_id, state, reported_at)
					VALUES ($1, $2, NOW() - $3::interval)`, nodeID, tc.identity, tc.reportAge)
				require.NoError(t, err)
			}
			_, err = db.Exec(`INSERT INTO dns_cluster_node_state (node_id, last_state) VALUES ($1, $2)`, nodeID, tc.applyState)
			require.NoError(t, err)
			if tc.generation > 0 {
				_, err = db.Exec(`UPDATE dns_cluster_node_state SET desired_generation = $2, applied_generation = $2,
					desired_digest = $3, desired_request_enc = '\x00' WHERE node_id = $1`, nodeID, tc.generation, bytes.Repeat([]byte{1}, 32))
				require.NoError(t, err)
			}

			req := httptest.NewRequest("GET", "/dns/health", nil)
			req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code, w.Body.String())
			var got admin.DNSClusterHealthResponse
			decodeData(t, w.Body.Bytes(), &got)
			require.Len(t, got.Nodes, 1)
			assert.Equal(t, tc.wantStatus, got.Nodes[0].Status)
			assert.Equal(t, tc.wantError, got.Nodes[0].Error)
		})
	}
}
