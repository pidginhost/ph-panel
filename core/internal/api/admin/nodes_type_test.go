package admin_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func nodeTypeRequest(t *testing.T, router *chi.Mux, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func nodeTypeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.Error
}

func TestAdminNodeTypeCreateAndValidate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	name := "ns-" + uuid.NewString()[:8]

	rec := nodeTypeRequest(t, router, token, "POST", "/nodes",
		`{"name":"`+name+`","ip_address":"192.0.2.53","node_type":"dns_only","ipv6_address":"2001:DB8::53"}`)
	require.Equalf(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
	var resp struct {
		Data models.Node `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	created := resp.Data
	require.NotEqual(t, uuid.Nil, created.ID)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, created.ID.String())
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, created.ID)
	})

	stored, err := repo.NewNodeRepo(db).FindByID(t.Context(), created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, models.NodeTypeDNSOnly, stored.NodeType)
	assert.Equal(t, "2001:db8::53", stored.IPv6Address)

	for _, tc := range []struct{ body, code string }{
		{`{"name":"bad-type","node_type":"other"}`, "invalid_node_type"},
		{`{"name":"bad-v6","ipv6_address":"fe80::1"}`, "invalid_ipv6_address"},
		{`{"name":"bad-v6","ipv6_address":"::ffff:192.0.2.1"}`, "invalid_ipv6_address"},
	} {
		rec := nodeTypeRequest(t, router, token, "POST", "/nodes", tc.body)
		assert.Equalf(t, http.StatusBadRequest, rec.Code, "POST %s: %s", tc.body, rec.Body.String())
		assert.Equal(t, tc.code, nodeTypeErrorCode(t, rec), "POST %s", tc.body)
	}

	for _, tc := range []struct{ body, code string }{
		{`{"node_type":"other"}`, "invalid_node_type"},
		{`{"ipv6_address":"2001:db8::/64"}`, "invalid_ipv6_address"},
	} {
		rec := nodeTypeRequest(t, router, token, "PUT", "/nodes/"+created.ID.String(), tc.body)
		assert.Equalf(t, http.StatusBadRequest, rec.Code, "PUT %s: %s", tc.body, rec.Body.String())
		assert.Equal(t, tc.code, nodeTypeErrorCode(t, rec), "PUT %s", tc.body)
	}
}

func TestAdminNodeTypeUpdateAudited(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, audit := setupTestRouterFull(t)
	token := ownerToken(t, ownerID)
	nodes := repo.NewNodeRepo(db)

	n := &models.Node{
		Name: "ns-" + uuid.NewString()[:8], Hostname: "ns.example.test", IPAddress: "192.0.2.54",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://192.0.2.54:9443",
		IPv6Address: "2001:db8::54",
	}
	require.NoError(t, nodes.Create(t.Context(), n))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, n.ID.String())
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
	})

	// An update that omits ipv6_address keeps the stored address.
	rec := nodeTypeRequest(t, router, token, "PUT", "/nodes/"+n.ID.String(),
		`{"ip_address":"192.0.2.54","node_type":"dns_only"}`)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	stored, err := nodes.FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, models.NodeTypeDNSOnly, stored.NodeType)
	assert.Equal(t, "2001:db8::54", stored.IPv6Address)

	audit.Flush()
	var raw []byte
	require.NoError(t, db.QueryRow(`SELECT details FROM audit_logs
		WHERE resource_type = 'node' AND resource_id = $1 AND action = $2
		ORDER BY created_at DESC LIMIT 1`, n.ID.String(), models.AuditUpdate).Scan(&raw))
	var details map[string]string
	require.NoError(t, json.Unmarshal(raw, &details))
	assert.Equal(t, map[string]string{"node_type": models.NodeTypeDNSOnly}, details)
}

func TestAdminNodeTypeDNSOnlyRefusedWithAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	n := &models.Node{
		Name: "host-" + uuid.NewString()[:8], Hostname: "host.example.test", IPAddress: "192.0.2.55",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://192.0.2.55:9443",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	userID, accountID := uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "nt-"+uuid.NewString()[:8], "nt-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id)
		VALUES ($1, $2, $3, 'active', $4, $5)`,
		accountID, userID, ownerID, "nt-"+uuid.NewString()[:8]+".example.com", n.ID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID)
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, n.ID.String())
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
	})

	rec := nodeTypeRequest(t, router, token, "PUT", "/nodes/"+n.ID.String(),
		`{"ip_address":"192.0.2.55","node_type":"dns_only"}`)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "node has accounts", nodeTypeErrorCode(t, rec))

	// A deleted account still references the node. The handler's count skips
	// it, so this exercises the database trigger and its 409 mapping.
	_, err = db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, accountID)
	require.NoError(t, err)
	rec = nodeTypeRequest(t, router, token, "PUT", "/nodes/"+n.ID.String(),
		`{"ip_address":"192.0.2.55","node_type":"dns_only"}`)
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "node has accounts", nodeTypeErrorCode(t, rec))

	stored, err := repo.NewNodeRepo(db).FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, models.NodeTypeHosting, stored.NodeType)
}

func TestAdminNodeTypeDNSOnlyRefusedByReferences(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	resellerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
		resellerID, "ntr-"+uuid.NewString()[:8], "ntr-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, resellerID) })

	for _, tc := range []struct {
		name, want string
		reference  func(node uuid.UUID) error
	}{
		{"allow_list", "node is in a reseller allow-list", func(node uuid.UUID) error {
			_, err := db.Exec(`UPDATE users SET allowed_node_ids = ARRAY[$2::uuid] WHERE id = $1`, resellerID, node)
			return err
		}},
		{"cpanel_migration", "node has an in-flight migration", func(node uuid.UUID) error {
			_, err := db.Exec(`INSERT INTO cpanel_migrations (created_by, reseller_id, source_kind, node_id)
				VALUES ($1, $1, 'upload', $2)`, resellerID, node)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &models.Node{
				Name: "ref-" + uuid.NewString()[:8], Hostname: "ref.example.test", IPAddress: "192.0.2.56",
				Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://192.0.2.56:9443",
			}
			require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
			t.Cleanup(func() {
				_, _ = db.Exec(`UPDATE users SET allowed_node_ids = NULL WHERE id = $1`, resellerID)
				_, _ = db.Exec(`DELETE FROM cpanel_migrations WHERE node_id = $1`, n.ID)
				_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, n.ID.String())
				_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
			})
			require.NoError(t, tc.reference(n.ID))

			rec := nodeTypeRequest(t, router, token, "PUT", "/nodes/"+n.ID.String(),
				`{"ip_address":"192.0.2.56","node_type":"dns_only"}`)
			require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
			assert.Equal(t, tc.want, nodeTypeErrorCode(t, rec))
		})
	}
}

// The body can arrive after a second request has committed a node update.
// Omitted fields must come from the row locked for this request.
func TestAdminNodeUpdatePreservesConcurrentTypeAndIPv6(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	nodes := repo.NewNodeRepo(db)
	n := &models.Node{Name: "race-" + uuid.NewString()[:8], IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive}
	require.NoError(t, nodes.Create(t.Context(), n))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'node' AND resource_id = $1`, n.ID.String())
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
	})
	req := httptest.NewRequest(http.MethodPut, "/nodes/"+n.ID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	req.Body = io.NopCloser(&nodeUpdateReader{
		Reader: strings.NewReader(`{"ip_address":"192.0.2.53","notes":"updated"}`),
		before: func() {
			n.NodeType = models.NodeTypeDNSOnly
			n.IPv6Address = "2001:db8::53"
			require.NoError(t, nodes.Update(t.Context(), n))
		},
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	stored, err := nodes.FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	require.Equal(t, models.NodeTypeDNSOnly, stored.NodeType)
	require.Equal(t, "2001:db8::53", stored.IPv6Address)
	require.Equal(t, "updated", stored.Notes)
}

type nodeUpdateReader struct {
	io.Reader
	before func()
}

func (r *nodeUpdateReader) Read(p []byte) (int, error) {
	if r.before != nil {
		r.before()
		r.before = nil
	}
	return r.Reader.Read(p)
}

func TestStaticInstallerRequiredOnlyForNewStaticNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	name := "static-" + uuid.NewString()[:8]
	body := `{"name":"` + name + `","ip_address":"192.0.2.5","node_type":"static"}`
	rec := nodeTypeRequest(t, router, token, "POST", "/nodes", body)
	require.Equal(t, 409, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "agent_too_old")
	n := &models.Node{Name: name, Hostname: name + ".test", IPAddress: "192.0.2.5", Mode: models.NodeModeAllInOne, NodeType: "static", Status: models.NodeStatusActive, AgentURL: "https://192.0.2.5:9443"}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM nodes WHERE id=$1", n.ID); require.NoError(t, err) })
	rec = nodeTypeRequest(t, router, token, "PUT", "/nodes/"+n.ID.String(), body)
	require.Equal(t, 200, rec.Code, rec.Body.String())
}
