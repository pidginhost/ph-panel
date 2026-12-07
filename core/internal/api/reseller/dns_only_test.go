package reseller_test

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func seedDNSOnlyNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "ns-" + uuid.NewString()[:8], Hostname: "ns.reseller.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, NodeType: models.NodeTypeDNSOnly,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
	return n.ID
}

// Account creation and cPanel imports pinned to a DNS-only node are refused
// with a 409 before anything is written.
func TestResellerMountRefusesDNSOnlyNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("ENCRYPTION_KEY", testEncryptionKey)
	router, db, ownerID := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	tok := makeToken(t, ownerID, "owner")
	dnsNode := seedDNSOnlyNode(t, db)

	post := func(t *testing.T, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("create account", func(t *testing.T) {
		username := "dns-" + uuid.NewString()[:8]
		rec := post(t, "/accounts", `{"username":"`+username+`","email":"`+username+`@example.test",
			"password":"testpass123","node_id":"`+dnsNode.String()+`"}`)
		require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
		assert.True(t, strings.Contains(errorCode(rec.Body.Bytes()), "node is DNS-only"), rec.Body.String())
		var users int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = $1`, username).Scan(&users))
		assert.Zero(t, users)
	})

	t.Run("cpanel migration", func(t *testing.T) {
		rec := post(t, "/cpanel-migrations", `{"source_kind":"upload","node_id":"`+dnsNode.String()+`"}`)
		require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
		assert.True(t, strings.Contains(errorCode(rec.Body.Bytes()), "node is DNS-only"), rec.Body.String())
		var jobs int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM cpanel_migrations WHERE node_id = $1`, dnsNode).Scan(&jobs))
		assert.Zero(t, jobs)
	})
}
