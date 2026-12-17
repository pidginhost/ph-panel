package admin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestNodeIPAddressPool(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	t.Cleanup(func() { _ = db.Close() })
	nodeID := seedAdminBackupLifecycleNode(t, db)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID) })

	hostAddrs := []string{"203.0.113.151", "2001:db8:3::151"}
	h := &Handler{db: db, nodes: repo.NewNodeRepo(db), accounts: repo.NewAccountRepo(db), users: repo.NewUserRepo(db),
		audit:     service.NewAuditLogger(db),
		hostAddrs: func(context.Context, uuid.UUID) ([]string, error) { return hostAddrs, nil }}
	router := chi.NewRouter()
	router.Get("/nodes/{id}/ip-addresses", h.ListNodeIPAddresses)
	router.Post("/nodes/{id}/ip-addresses", h.CreateNodeIPAddress)
	router.Put("/nodes/{id}/ip-addresses/{ipID}", h.UpdateNodeIPAddress)
	router.Delete("/nodes/{id}/ip-addresses/{ipID}", h.DeleteNodeIPAddress)
	base := "/nodes/" + nodeID.String() + "/ip-addresses"
	send := func(method, path string, body any) (int, []byte) {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(raw)))
		return rec.Code, rec.Body.Bytes()
	}
	data := func(body []byte, out any) {
		t.Helper()
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &envelope), string(body))
		require.NoError(t, json.Unmarshal(envelope.Data, out), string(body))
	}
	errCode := func(body []byte) string {
		var answer struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(body, &answer), string(body))
		return answer.Error
	}

	code, body := send(http.MethodPost, base, nodeIPAddressRequest{Address: "203.0.113.152"})
	require.Equal(t, http.StatusUnprocessableEntity, code)
	require.Equal(t, "ip_not_on_node", errCode(body))

	code, body = send(http.MethodPost, base, nodeIPAddressRequest{Address: "127.0.0.1"})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "invalid_ip", errCode(body))

	code, body = send(http.MethodPost, base, nodeIPAddressRequest{Address: "203.0.113.151", Hostname: "bad name"})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "invalid_hostname", errCode(body))

	code, body = send(http.MethodPost, base, nodeIPAddressRequest{Address: "203.0.113.151", Hostname: "MX1.Example.COM."})
	require.Equal(t, http.StatusCreated, code, string(body))
	var v4 models.NodeIPAddress
	data(body, &v4)
	require.Equal(t, "mx1.example.com", v4.Hostname)

	code, body = send(http.MethodPost, base, nodeIPAddressRequest{Address: "2001:DB8:3:0::151"})
	require.Equal(t, http.StatusCreated, code, string(body))
	var v6 models.NodeIPAddress
	data(body, &v6)
	require.Equal(t, "2001:db8:3::151", v6.Address)

	code, body = send(http.MethodPost, base, nodeIPAddressRequest{Address: "203.0.113.151"})
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "ip_address_in_use", errCode(body))

	hostAddrs = []string{"203.0.113.151"}
	code, body = send(http.MethodGet, base, nil)
	require.Equal(t, http.StatusOK, code)
	var list []nodeIPAddressView
	data(body, &list)
	require.Len(t, list, 2)
	require.Equal(t, "203.0.113.151", list[0].Address)
	require.True(t, *list[0].OnHost)
	require.False(t, *list[1].OnHost, "the address left the node's interfaces")

	code, body = send(http.MethodPut, base+"/"+v6.ID.String(), nodeIPAddressRequest{Hostname: "mx6.example.com"})
	require.Equal(t, http.StatusOK, code, string(body))

	account, cleanup := seedPoolAccount(t, db, nodeID)
	t.Cleanup(cleanup)
	_, err := db.Exec(`UPDATE node_ip_addresses SET account_id=$1 WHERE id=$2`, account, v4.ID)
	require.NoError(t, err)
	code, body = send(http.MethodDelete, base+"/"+v4.ID.String(), nil)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "ip_address_assigned", errCode(body))

	code, _ = send(http.MethodDelete, base+"/"+v6.ID.String(), nil)
	require.Equal(t, http.StatusOK, code)
	code, body = send(http.MethodDelete, base+"/"+v6.ID.String(), nil)
	require.Equal(t, http.StatusNotFound, code)
	require.Equal(t, "ip_address_not_found", errCode(body))
}

func seedPoolAccount(t *testing.T, db *sql.DB, nodeID uuid.UUID) (uuid.UUID, func()) {
	t.Helper()
	userID, resellerID, accountID := uuid.New(), uuid.New(), uuid.New()
	suffix := uuid.NewString()[:8]
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
		userID, "pool-u-"+suffix, "pool-u-"+suffix+"@test.local", resellerID, "pool-r-"+suffix, "pool-r-"+suffix+"@test.local")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		accountID, userID, resellerID, nodeID, "pool-"+suffix+".test", "/home/pool-u-"+suffix)
	require.NoError(t, err)
	return accountID, func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
	}
}

func TestDedicatedMigrationRefusal(t *testing.T) {
	rec := httptest.NewRecorder()
	respondMoveRefusal(rec, httptest.NewRequest(http.MethodPost, "/", nil), uuid.New(), nil, service.ErrNoDedicatedIPAvailable)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.JSONEq(t, `{"error":"no_dedicated_ip_available"}`, rec.Body.String())
}
