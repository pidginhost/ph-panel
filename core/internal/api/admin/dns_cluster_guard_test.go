package admin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// guardFleet writes the fleet nameserver list for nodes and restores the
// previous value afterwards.
func guardFleet(t *testing.T, db *sql.DB, nodes ...uuid.UUID) {
	t.Helper()
	var prev sql.NullString
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, service.FleetNameserversKey).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
		if prev.Valid {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, prev.String)
		}
	})
	type entry struct {
		Name   string    `json:"name"`
		NodeID uuid.UUID `json:"node_id"`
	}
	doc := struct {
		Version  int     `json:"version"`
		Revision int64   `json:"revision"`
		Entries  []entry `json:"entries"`
	}{Version: 1, Revision: 1}
	for i, n := range nodes {
		doc.Entries = append(doc.Entries, entry{Name: "ns" + string(rune('1'+i)) + ".example.com", NodeID: n})
	}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.FleetNameserversKey, string(raw))
	require.NoError(t, err)
}

func guardNode(t *testing.T, db *sql.DB, ip string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "guard-" + uuid.NewString()[:8], Hostname: "guard-" + uuid.NewString()[:8] + ".example.net",
		IPAddress: ip, Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 100,
		AgentURL: "https://127.0.0.1:1", AgentToken: "tok", DNSEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, n.ID.String())
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
	})
	return n.ID
}

func guardErrorBody(t *testing.T, body []byte) (string, string) {
	t.Helper()
	var resp struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	return resp.Error, resp.Detail
}

func TestAdminClusterGuardRefusesDirectAccountNodeChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	p1, p2 := guardNode(t, db, "203.0.113.61"), guardNode(t, db, "203.0.113.62")
	from, to := guardNode(t, db, "203.0.113.63"), guardNode(t, db, "203.0.113.64")
	guardFleet(t, db, p1, p2)

	userID, accountID := uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "guard-u-"+uuid.NewString()[:8], "guard-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id) VALUES ($1, $2, $3, 'active', $4, $5)`,
		accountID, userID, ownerID, "guard-"+uuid.NewString()[:8]+".example.com", from)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'account' AND resource_id = $1`, accountID.String())
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	})

	rec := nodeTypeRequest(t, router, token, "PUT", "/accounts/"+accountID.String(), `{"node_id":"`+to.String()+`"}`)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	code, detail := guardErrorBody(t, rec.Body.Bytes())
	assert.Equal(t, "dns_cluster_move_unavailable", code)
	assert.Equal(t, service.ErrClusterMoveUnavailable.Error(), detail)
	var node uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, accountID).Scan(&node))
	assert.Equal(t, from, node, "the account stays on its node")

	rec = nodeTypeRequest(t, router, token, "PUT", "/accounts/"+accountID.String(), `{"node_id":"`+from.String()+`","override_max_domains":3}`)
	require.Equalf(t, http.StatusOK, rec.Code, "an edit that keeps the node is allowed: %s", rec.Body.String())

	// Standalone again, but a zone was confirmed while clustered.
	guardFleet(t, db, p1)
	domainID := uuid.New()
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/x/public_html')`,
		domainID, accountID, "guard-confirmed-"+uuid.NewString()[:8]+".example.com")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, domainID) })
	_, err = db.Exec(`INSERT INTO dns_zones (domain_id, primary_confirmed_at, primary_confirmed_revision, primary_confirmed_node_id)
		VALUES ($1, NOW(), 1, $2)`, domainID, from)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE nodes SET dns_enabled = false WHERE id = $1`, from) // no DNSSEC lookup needed
	require.NoError(t, err)
	rec = nodeTypeRequest(t, router, token, "PUT", "/accounts/"+accountID.String(), `{"node_id":"`+to.String()+`"}`)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	code, _ = guardErrorBody(t, rec.Body.Bytes())
	assert.Equal(t, "dns_cluster_move_unavailable", code)
}

func TestAdminClusterGuardAllowsStaticAccountNodeChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	p1, p2 := guardNode(t, db, "203.0.113.81"), guardNode(t, db, "203.0.113.82")
	from, to := guardNode(t, db, "203.0.113.83"), guardNode(t, db, "203.0.113.84")
	guardFleet(t, db, p1, p2)
	for _, node := range []uuid.UUID{from, to} {
		_, err := db.Exec(`UPDATE nodes SET node_type = 'static' WHERE id = $1`, node)
		require.NoError(t, err)
		require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
			NodeID: node, ReceivedAt: time.Now().UTC(),
			Capabilities: []string{models.StaticSitesCapability, models.StaticProfileCapability},
		}))
	}

	userID, accountID := uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "guard-u-"+uuid.NewString()[:8], "guard-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID) })
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $3, 'active', $4, $5, 'static', 'static', '')`,
		accountID, userID, ownerID, "guard-"+uuid.NewString()[:8]+".example.com", from)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'account' AND resource_id = $1`, accountID.String())
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
	})

	rec := nodeTypeRequest(t, router, token, "PUT", "/accounts/"+accountID.String(), `{"node_id":"`+to.String()+`"}`)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var node uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, accountID).Scan(&node))
	assert.Equal(t, to, node)
}

func TestAdminClusterGuardProtectsPublisherNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, _ := setupTestRouterWith(t, func(h *admin.Handler) {
		pool, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = pool.Close() })
		h.WithBackups(nil, nil, service.NewBackupService(pool, nil, nil, nil), nil)
	})
	token := ownerToken(t, ownerID)
	p1, p2 := guardNode(t, db, "203.0.113.65"), guardNode(t, db, "203.0.113.66")
	guardFleet(t, db, p1, p2)
	path := "/nodes/" + p1.String()
	base := `"name":"guard-renamed","ip_address":"203.0.113.65","dns_enabled":true`

	for name, body := range map[string]string{
		"address change": `{"name":"guard-renamed","ip_address":"203.0.113.99","dns_enabled":true}`,
		"ipv6 added":     `{` + base + `,"ipv6_address":"2001:db8::65"}`,
		"dns disabled":   `{"name":"guard-renamed","ip_address":"203.0.113.65","dns_enabled":false}`,
		"type change":    `{` + base + `,"node_type":"dns_only"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := nodeTypeRequest(t, router, token, "PUT", path, body)
			require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
			code, detail := guardErrorBody(t, rec.Body.Bytes())
			assert.Equal(t, "dns_cluster_node_in_use", code)
			assert.Equal(t, service.ErrClusterNodeInUse.Error(), detail)
		})
	}
	n, err := repo.NewNodeRepo(db).FindByID(t.Context(), p1)
	require.NoError(t, err)
	assert.Equal(t, "203.0.113.65", n.IPAddress)
	assert.True(t, n.DNSEnabled)

	rec := nodeTypeRequest(t, router, token, "PUT", path, `{`+base+`,"notes":"rack 4"}`)
	require.Equalf(t, http.StatusOK, rec.Code, "other edits stay allowed: %s", rec.Body.String())

	rec = nodeTypeRequest(t, router, token, "DELETE", path, ``)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	code, _ := guardErrorBody(t, rec.Body.Bytes())
	assert.Equal(t, "dns_cluster_node_in_use", code)
	n, err = repo.NewNodeRepo(db).FindByID(t.Context(), p1)
	require.NoError(t, err)
	assert.NotNil(t, n, "the publisher is not deleted")
}

// guardAccountZone puts an account with one DNS zone on node.
func guardAccountZone(t *testing.T, db *sql.DB, ownerID, node uuid.UUID) {
	t.Helper()
	userID, accountID, domainID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "guard-u-"+uuid.NewString()[:8], "guard-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	name := "guard-" + uuid.NewString()[:8] + ".example.com"
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id) VALUES ($1, $2, $3, 'active', $4, $5)`,
		accountID, userID, ownerID, name, node)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/x/public_html')`, domainID, accountID, name)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, domainID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, domainID)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	})
}

// A hosting node without DNS is not a zone primary: its address edits are
// allowed while the cluster is active, and turning DNS on is a capacity
// question, never a refusal for a node the cluster depends on.
func TestAdminClusterGuardHostingNodeWithoutDNS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	p1, p2 := guardNode(t, db, "203.0.113.71"), guardNode(t, db, "203.0.113.72")
	guardFleet(t, db, p1, p2)
	web := guardNode(t, db, "203.0.113.73")
	// Enabling DNS gives the new primary a transfer key, kept until the node goes.
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`, web) })
	_, err := db.Exec(`UPDATE nodes SET dns_enabled = false WHERE id = $1`, web)
	require.NoError(t, err)
	guardAccountZone(t, db, ownerID, web)
	path := "/nodes/" + web.String()

	rec := nodeTypeRequest(t, router, token, "PUT", path, `{"name":"guard-web","ip_address":"203.0.113.74","dns_enabled":false}`)
	require.Equalf(t, http.StatusOK, rec.Code, "a web-only node's address edit is allowed: %s", rec.Body.String())

	rec = nodeTypeRequest(t, router, token, "PUT", path, `{"name":"guard-web","ip_address":"203.0.113.74","dns_enabled":true}`)
	if rec.Code != http.StatusOK {
		require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
		code, _ := guardErrorBody(t, rec.Body.Bytes())
		assert.Equal(t, "dns_cluster_capacity", code)
	}
}

// A node whose only tie to the cluster is a zone removal it has not
// confirmed is refused with the deletion reason, not a later feature.
func TestAdminClusterGuardPendingDeletionReason(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, _ := setupTestRouterWith(t, func(h *admin.Handler) {
		pool, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = pool.Close() })
		h.WithBackups(nil, nil, service.NewBackupService(pool, nil, nil, nil), nil)
	})
	token := ownerToken(t, ownerID)
	node := guardNode(t, db, "203.0.113.75")
	_, err := db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'held.example.com', $2, $3, false, false, 'none')`, uuid.New(), node, uuid.New())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_cluster_tombstones WHERE node_id = $1`, node) })
	path := "/nodes/" + node.String()

	for name, req := range map[string]struct{ method, body string }{
		"address change": {"PUT", `{"name":"guard-held","ip_address":"203.0.113.76","dns_enabled":true}`},
		"delete":         {"DELETE", ``},
	} {
		t.Run(name, func(t *testing.T) {
			rec := nodeTypeRequest(t, router, token, req.method, path, req.body)
			require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
			code, detail := guardErrorBody(t, rec.Body.Bytes())
			assert.Equal(t, "dns_zone_deletion_pending", code)
			assert.Equal(t, service.ErrNodeZoneDeletionPending.Error(), detail)
		})
	}
}

type promoteAgent struct {
	agentv1.UnimplementedDNSServiceServer
	err error
}

func (a *promoteAgent) PromoteZone(context.Context, *agentv1.PromoteZoneRequest) (*agentv1.PromoteZoneResponse, error) {
	if a.err != nil {
		return nil, a.err
	}
	return &agentv1.PromoteZoneResponse{Success: true, Message: "promoted", Serial: 7}, nil
}

func startPromoteAgent(t *testing.T, agent agentv1.DNSServiceServer) service.AgentDialer {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterDNSServiceServer(srv, agent)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///promote-bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
}

func TestAdminPromoteManagedZoneIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &promoteAgent{}
	router, db, ownerID, _, _ := setupTestRouterWith(t, func(h *admin.Handler) {
		h.WithApplyDialer(startPromoteAgent(t, agent))
	})
	token := ownerToken(t, ownerID)
	node := guardNode(t, db, "203.0.113.67")
	body := `{"node_id":"` + node.String() + `","zone":"example.com","acl":"transfer-acl"}`

	rec := nodeTypeRequest(t, router, token, "POST", "/dns/promote", body)
	require.Equalf(t, http.StatusOK, rec.Code, "an unmanaged zone still promotes: %s", rec.Body.String())

	agent.err = status.Error(codes.FailedPrecondition, "zone is managed by the DNS cluster; move the account instead")
	rec = nodeTypeRequest(t, router, token, "POST", "/dns/promote", body)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	code, detail := guardErrorBody(t, rec.Body.Bytes())
	assert.Equal(t, "dns_zone_managed", code)
	assert.Equal(t, "This zone is managed by the DNS cluster. Account moves require the later move feature.", detail)
}

func TestAdminNodeDNSClusterStatusCountsPendingDeletions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	node := guardNode(t, db, "203.0.113.68")
	for i, acked := range []bool{false, false, true} {
		_, err := db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete, acked_at)
			VALUES ($1, $2, $3, $4, false, false, 'none', CASE WHEN $5 THEN NOW() END)`,
			uuid.New(), "gone"+string(rune('a'+i))+".example.com", node, uuid.New(), acked)
		require.NoError(t, err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_cluster_tombstones WHERE node_id = $1`, node) })
	rec := nodeTypeRequest(t, router, token, "GET", "/nodes/"+node.String()+"/dns-cluster", ``)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var view struct {
		Data struct {
			PendingDeletions int `json:"pending_deletions"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, 2, view.Data.PendingDeletions)
}

// Saving a list that adds a publisher stages it; the saved list stays
// what customers and new zones use until the stage activates.
func TestAdminDNSNameserversPutStagesNewPublishers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, _ := setupTestRouterFull(t)
	token := ownerToken(t, ownerID)
	isolateFleetNameservers(t, db)
	_, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`) })
	n1 := createNSNode(t, db, "192.0.2.74", "")
	n2 := createNSNode(t, db, "192.0.2.75", "")

	rec := nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers",
		`{"revision":0,"entries":[{"name":"ns1.stage.example.test","node_id":"`+n1.ID.String()+`"}]}`)
	require.Equalf(t, http.StatusOK, rec.Code, "a first single name is written at once: %s", rec.Body.String())

	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers", `{"revision":1,"entries":[
		{"name":"ns1.stage.example.test","node_id":"`+n1.ID.String()+`"},
		{"name":"ns2.stage.example.test","node_id":"`+n2.ID.String()+`"}]}`)
	require.Equalf(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"stage"`)

	rec = nodeTypeRequest(t, router, token, "GET", "/dns/nameservers/stage", ``)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), n2.ID.String(), "the new node is the candidate")
	rec = nodeTypeRequest(t, router, token, "GET", "/dns/nameservers", ``)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "ns2.stage.example.test", "the active list is unchanged while staging")
}

// The node wipes the account on the tenant event, so a refused termination
// sends none.
func TestAdminNameserverZoneCannotBeTerminated(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupTestRouterWithEvents(t)
	node := guardNode(t, db, "203.0.113.66")
	guardFleet(t, db, node)
	sent := 0
	events.On(service.EventTenantDeleted, func(context.Context, service.Event) { sent++ })

	userID, accountID, domainID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "guard-u-"+uuid.NewString()[:8], "guard-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	})
	name := "guard-" + uuid.NewString()[:8] + ".example.net"
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id) VALUES ($1, $2, $3, 'active', $4, $5)`,
		accountID, userID, ownerID, name, node)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/x/public_html')`, domainID, accountID, name)
	require.NoError(t, err)
	_, err = db.Exec(`WITH z AS (INSERT INTO dns_zones (domain_id) VALUES ($1) RETURNING id)
		INSERT INTO dns_records (zone_id, type, name, content, ttl) SELECT id, 'A', 'ns1', '203.0.113.66', 3600 FROM z`, domainID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE system_settings SET value = replace(value, 'ns1.example.com', $2) WHERE key = $1`,
		service.FleetNameserversKey, "ns1."+name)
	require.NoError(t, err)

	terminate := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/accounts/"+accountID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	rec := terminate()
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	code, _ := guardErrorBody(t, rec.Body.Bytes())
	assert.Equal(t, "zone_holds_nameservers", code)
	assert.Zero(t, sent, "the node was told to remove a kept account")
	records := 0
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM accounts a JOIN domains d ON d.account_id = a.id AND d.status = 'active'
		JOIN dns_zones z ON z.domain_id = d.id JOIN dns_records r ON r.zone_id = z.id WHERE a.id = $1`, accountID).Scan(&records))
	assert.Equal(t, 1, records)

	// The parent of a nameserver's name alone keeps nobody.
	_, err = db.Exec(`DELETE FROM dns_records r USING dns_zones z WHERE z.id = r.zone_id AND z.domain_id = $1`, domainID)
	require.NoError(t, err)
	rec = terminate()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, sent)
}
