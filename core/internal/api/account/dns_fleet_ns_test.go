package account_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// useFleetNameservers stores names as the committed fleet nameserver
// setting for the rest of the test and restores the previous value
// afterwards. No names leaves the setting unset. It uses its own
// connection so the restore still runs after the test closes its own.
func useFleetNameservers(t *testing.T, names ...string) {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	key := service.FleetNameserversKey
	var prev sql.NullString
	err = db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, key).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read %s: %v", key, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key)
		if prev.Valid {
			_, _ = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, key, prev.String)
		}
	})
	_, err = db.Exec(`DELETE FROM system_settings WHERE key = $1`, key)
	require.NoError(t, err)
	if len(names) == 0 {
		return
	}
	entries := make([]service.FleetNameserver, len(names))
	for i, n := range names {
		entries[i] = service.FleetNameserver{Name: n, NodeID: uuid.New()}
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "entries": entries})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, key, string(raw))
	require.NoError(t, err)
}

func TestDNSZoneAutoCreatePublishesFleetNameservers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domainID := mainDomainID(t, db, accountID)

	rec := doJSON(t, router, accountToken(t, userID), "GET", "/domains/"+domainID+"/dns", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	want := []string{"ns1.fleet.test.", "ns2.fleet.test."}
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(domainID))
	require.NoError(t, err)
	require.NotNil(t, zone)
	require.Equal(t, want, []string(zone.Nameservers))
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var apex []string
	for _, r := range records {
		if r.Type == "NS" && r.Name == "@" {
			apex = append(apex, r.Content)
		}
	}
	sort.Strings(apex)
	require.Equal(t, want, apex)
}

func TestDNSZoneAutoCreateWithoutFleetNameserversIsUnavailable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t)
	domainID := mainDomainID(t, db, accountID)

	rec := doJSON(t, router, accountToken(t, userID), "GET", "/domains/"+domainID+"/dns", "")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"dns_setup_required"}`, rec.Body.String())

	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(domainID))
	require.NoError(t, err)
	require.Nil(t, zone)
}

func TestDNSZoneAutoCreateRefusesLongLegacyName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domainID := mainDomainID(t, db, accountID)
	name := domainnametest.OfLength("legacy"+uuid.NewString()[:8], 235)
	_, err := db.Exec(`UPDATE domains SET name=$1 WHERE id=$2`, name, domainID)
	require.NoError(t, err)
	rec := doJSON(t, router, accountToken(t, userID), "GET", "/domains/"+domainID+"/dns", "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"domain_name_too_long"}`, rec.Body.String())
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(domainID))
	require.NoError(t, err)
	require.Nil(t, zone)
}
