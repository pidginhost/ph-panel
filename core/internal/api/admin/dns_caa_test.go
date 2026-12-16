package admin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type caaIssuersView struct {
	Issuers  []string `json:"issuers"`
	Defaults []string `json:"defaults"`
}

// isolateCAAIssuers clears the fleet-wide issuer list for the test and puts
// back what the shared database held before.
func isolateCAAIssuers(t *testing.T, db *sql.DB) {
	t.Helper()
	var prev string
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, service.CAAIssuersKey).Scan(&prev)
	hadPrev := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read %s: %v", service.CAAIssuersKey, err)
	}
	_, err = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.CAAIssuersKey)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.CAAIssuersKey)
		if hadPrev {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.CAAIssuersKey, prev)
		}
	})
}

func TestAdminDNSCAAIssuers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Publishing walks every zone in the database; the test only checks
	// that a save starts it, so other tests' zones stay as they are.
	reconciled := make(chan struct{}, 4)
	router, db, ownerID, _, audit := setupTestRouterWith(t, func(h *admin.Handler) {
		h.WithCAAReconcile(func(context.Context) error {
			reconciled <- struct{}{}
			return nil
		})
	})
	token := ownerToken(t, ownerID)
	isolateCAAIssuers(t, db)

	rec := nodeTypeRequest(t, router, token, "GET", "/dns/caa", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var view struct{ Data caaIssuersView }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Empty(t, view.Data.Issuers)
	assert.NotNil(t, view.Data.Issuers, "an empty list, not null")
	assert.Equal(t, []string{"letsencrypt.org", "sectigo.com"}, view.Data.Defaults)

	for _, body := range []string{`{"issuers":["not a domain"]}`, `{"issuers":["https://ca.example.net"]}`, `nope`} {
		rec = nodeTypeRequest(t, router, token, "PUT", "/dns/caa", body)
		require.Equalf(t, http.StatusBadRequest, rec.Code, "%s: %s", body, rec.Body.String())
	}
	select {
	case <-reconciled:
		t.Fatal("a refused save must not republish")
	default:
	}

	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/caa", `{"issuers":["CA.Example.NET.","letsencrypt.org"]}`)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	view = struct{ Data caaIssuersView }{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, []string{"ca.example.net"}, view.Data.Issuers)
	select {
	case <-reconciled:
	case <-time.After(5 * time.Second):
		t.Fatal("a save republishes the CAA records")
	}

	rec = nodeTypeRequest(t, router, token, "GET", "/dns/caa", "")
	view = struct{ Data caaIssuersView }{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, []string{"ca.example.net"}, view.Data.Issuers)

	audit.Flush()
	var raw []byte
	require.NoError(t, db.QueryRow(`SELECT details FROM audit_logs
		WHERE resource_type = 'dns_caa_issuers' AND resource_id = $1 AND action = $2
		ORDER BY created_at DESC LIMIT 1`, service.CAAIssuersKey, models.AuditUpdate).Scan(&raw))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'dns_caa_issuers'`) })
	assert.JSONEq(t, `{"issuers":["ca.example.net"]}`, string(raw))
}
