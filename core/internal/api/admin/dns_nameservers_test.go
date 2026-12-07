package admin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type nameserversView struct {
	Revision int64 `json:"revision"`
	Entries  []struct {
		Name     string    `json:"name"`
		NodeID   uuid.UUID `json:"node_id"`
		NodeName string    `json:"node_name"`
		Warnings []string  `json:"warnings"`
	} `json:"entries"`
}

// isolateFleetNameservers clears the fleet-wide setting and any
// nameserver stage for the test and puts back the setting the shared
// database held before.
func isolateFleetNameservers(t *testing.T, db *sql.DB) {
	t.Helper()
	var prev string
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, service.FleetNameserversKey).Scan(&prev)
	hadPrev := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read %s: %v", service.FleetNameserversKey, err)
	}
	_, err = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
	require.NoError(t, err)
	_, err = db.Exec(`DELETE FROM dns_ns_stage_jobs`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`)
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
		if hadPrev {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, prev)
		}
	})
}

func createNSNode(t *testing.T, db *sql.DB, ipv4, ipv6 string) *models.Node {
	t.Helper()
	n := &models.Node{
		Name: "fleetns-" + uuid.NewString()[:8], Hostname: "fleetns.example.test", IPAddress: ipv4, IPv6Address: ipv6,
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://" + ipv4 + ":9443",
		DNSEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
	return n
}

func TestAdminDNSNameserversPutGet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	lookups := map[string][]netip.Addr{
		"ns1.fleet.example.test": {netip.MustParseAddr("192.0.2.71"), netip.MustParseAddr("2001:db8::71")},
		"ns2.fleet.example.test": {netip.MustParseAddr("198.51.100.9")},
	}
	router, db, ownerID, _, audit := setupTestRouterWith(t, func(h *admin.Handler) {
		h.WithNameserverLookup(func(_ context.Context, host string) ([]netip.Addr, error) {
			if addrs, ok := lookups[host]; ok {
				return addrs, nil
			}
			return nil, errors.New("no such host")
		})
	})
	token := ownerToken(t, ownerID)
	isolateFleetNameservers(t, db)
	n1 := createNSNode(t, db, "192.0.2.71", "2001:db8::71")
	n2 := createNSNode(t, db, "192.0.2.72", "")
	n3 := createNSNode(t, db, "192.0.2.73", "")

	rec := nodeTypeRequest(t, router, token, "GET", "/dns/nameservers", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var view struct{ Data nameserversView }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, int64(0), view.Data.Revision)
	assert.Empty(t, view.Data.Entries)

	// The first save of several names is staged; the list stays unset.
	body := `{"revision":0,"entries":[
		{"name":"NS1.Fleet.Example.Test.","node_id":"` + n1.ID.String() + `"},
		{"name":"ns2.fleet.example.test","node_id":"` + n2.ID.String() + `"},
		{"name":"ns3.fleet.example.test","node_id":"` + n3.ID.String() + `"}]}`
	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers", body)
	require.Equalf(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	_, err := db.Exec(`DELETE FROM dns_ns_stage_jobs`)
	require.NoError(t, err)

	// A single first name is written at once.
	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers",
		`{"revision":0,"entries":[{"name":"NS1.Fleet.Example.Test.","node_id":"`+n1.ID.String()+`"}]}`)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	view = struct{ Data nameserversView }{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, int64(1), view.Data.Revision)
	require.Len(t, view.Data.Entries, 1)
	assert.Equal(t, "ns1.fleet.example.test", view.Data.Entries[0].Name)

	audit.Flush()
	var raw []byte
	require.NoError(t, db.QueryRow(`SELECT details FROM audit_logs
		WHERE resource_type = 'dns_nameservers' AND resource_id = $1 AND action = $2
		ORDER BY created_at DESC LIMIT 1`, service.FleetNameserversKey, models.AuditUpdate).Scan(&raw))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'dns_nameservers'`) })
	var details struct {
		Revision int64             `json:"revision"`
		Entries  []json.RawMessage `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(raw, &details))
	assert.Equal(t, int64(1), details.Revision)
	assert.Len(t, details.Entries, 1)

	// A three-name list, as an activated stage or an upgrade leaves it.
	_, err = db.Exec(`UPDATE system_settings SET value = $2 WHERE key = $1`, service.FleetNameserversKey,
		`{"version":1,"revision":2,"entries":[{"name":"ns1.fleet.example.test","node_id":"`+n1.ID.String()+
			`"},{"name":"ns2.fleet.example.test","node_id":"`+n2.ID.String()+
			`"},{"name":"ns3.fleet.example.test","node_id":"`+n3.ID.String()+`"}]}`)
	require.NoError(t, err)
	rec = nodeTypeRequest(t, router, token, "GET", "/dns/nameservers", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	view = struct{ Data nameserversView }{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	assert.Equal(t, int64(2), view.Data.Revision)
	require.Len(t, view.Data.Entries, 3)
	e1, e2, e3 := view.Data.Entries[0], view.Data.Entries[1], view.Data.Entries[2]
	assert.Equal(t, n1.ID, e1.NodeID)
	assert.Equal(t, n1.Name, e1.NodeName)
	assert.NotNil(t, e1.Warnings)
	assert.Empty(t, e1.Warnings, "A and AAAA match the node")
	assert.Equal(t, []string{"does not resolve to node address"}, e2.Warnings)
	require.Len(t, e3.Warnings, 1)
	assert.Contains(t, e3.Warnings[0], "lookup failed")

	// The client's revision is stale now.
	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers", body)
	assert.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "nameservers_revision_conflict", nodeTypeErrorCode(t, rec))

	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers",
		`{"revision":2,"entries":[{"name":"*.fleet.example.test","node_id":"`+n1.ID.String()+`"}]}`)
	assert.Equalf(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	var invalid struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &invalid))
	assert.Equal(t, "invalid_nameservers", invalid.Error, "the code is fixed; the reason goes in detail")
	assert.Contains(t, invalid.Detail, "not a valid nameserver hostname")
}

func TestAdminDNSNameserverApplyStartStatusCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, audit := setupTestRouterWith(t, nil)
	token := ownerToken(t, ownerID)
	isolateFleetNameservers(t, db)
	_, err := db.Exec(`DELETE FROM dns_ns_apply_jobs`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_ns_apply_jobs`)
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'dns_nameserver_apply'`)
	})
	type applyView struct {
		Data struct {
			Job *struct {
				ID          uuid.UUID `json:"id"`
				Phase       string    `json:"phase"`
				Revision    int64     `json:"settings_revision"`
				Nameservers []string  `json:"nameservers"`
			} `json:"job"`
			PendingZones      []json.RawMessage `json:"pending_zones"`
			PendingZonesTotal int               `json:"pending_zones_total"`
		}
	}
	decode := func(body []byte) applyView {
		var v applyView
		require.NoError(t, json.Unmarshal(body, &v))
		return v
	}

	rec := nodeTypeRequest(t, router, token, "GET", "/dns/nameservers/apply", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Nil(t, decode(rec.Body.Bytes()).Data.Job)

	rec = nodeTypeRequest(t, router, token, "POST", "/dns/nameservers/apply", "")
	assert.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "nameservers_not_configured", nodeTypeErrorCode(t, rec))

	node := createNSNode(t, db, "192.0.2.74", "")
	rec = nodeTypeRequest(t, router, token, "PUT", "/dns/nameservers",
		`{"revision":0,"entries":[{"name":"ns1.apply.example.test","node_id":"`+node.ID.String()+`"}]}`)
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rec = nodeTypeRequest(t, router, token, "POST", "/dns/nameservers/apply", "")
	require.Equalf(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	started := decode(rec.Body.Bytes()).Data.Job
	require.NotNil(t, started)
	assert.Equal(t, models.NSApplyPhaseApply, started.Phase)
	assert.Equal(t, int64(1), started.Revision)
	assert.Equal(t, []string{"ns1.apply.example.test."}, started.Nameservers)

	rec = nodeTypeRequest(t, router, token, "POST", "/dns/nameservers/apply", "")
	assert.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "nameserver_apply_running", nodeTypeErrorCode(t, rec))

	rec = nodeTypeRequest(t, router, token, "GET", "/dns/nameservers/apply", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	status := decode(rec.Body.Bytes())
	require.NotNil(t, status.Data.Job)
	assert.Equal(t, started.ID, status.Data.Job.ID)
	assert.NotNil(t, status.Data.PendingZones)
	assert.Zero(t, status.Data.PendingZonesTotal)

	rec = nodeTypeRequest(t, router, token, "POST", "/dns/nameservers/apply/cancel", "")
	require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, models.NSApplyPhaseCanceled, decode(rec.Body.Bytes()).Data.Job.Phase)
	rec = nodeTypeRequest(t, router, token, "POST", "/dns/nameservers/apply/cancel", "")
	assert.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "nameserver_apply_not_running", nodeTypeErrorCode(t, rec))

	audit.Flush()
	var actions []string
	rows, err := db.Query(`SELECT action FROM audit_logs
		WHERE resource_type = 'dns_nameserver_apply' AND resource_id = $1 ORDER BY created_at`, started.ID.String())
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var a string
		require.NoError(t, rows.Scan(&a))
		actions = append(actions, a)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{models.AuditCreate, models.AuditUpdate}, actions)
}
