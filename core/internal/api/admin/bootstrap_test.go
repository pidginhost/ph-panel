package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBootstrap_IssueToken_CANotConfiguredReturns503(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// setupTestRouter builds admin.NewHandler with caMgr=nil, so every
	// bootstrap route must 503 with ca_not_configured. This is the
	// signal to operators running in HTTP-only mode that PKI needs to
	// be enabled before they can use the bootstrap UI.
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID := uuid.New()
	req := httptest.NewRequest("POST", "/nodes/"+nodeID.String()+"/bootstrap/token", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, 503, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "ca_not_configured", body["error"])
}

func TestBootstrap_Run_CANotConfiguredReturns503(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID := uuid.New()
	body, _ := json.Marshal(map[string]string{"token": "whatever"})
	req := httptest.NewRequest("POST", "/nodes/"+nodeID.String()+"/bootstrap", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, 503, w.Code)
}
