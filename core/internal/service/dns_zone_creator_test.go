package service_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// useFleetNameservers stores names as the committed fleet nameserver
// setting for the rest of the test and restores the previous value
// afterwards. No names leaves the setting unset. It uses its own
// connection so the restore still runs after the test closes its own.
func useFleetNameservers(t *testing.T, names ...string) {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	key := service.FleetNameserversKey
	var prev sql.NullString
	err := db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, key).Scan(&prev)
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

func seedZoneCreatorDomain(t *testing.T, db *sql.DB) *models.Domain {
	t.Helper()
	domain := &models.Domain{
		AccountID:    seedBandwidthAccount(t, db, 1000, nil),
		Name:         "zc-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })
	return domain
}

func apexNS(t *testing.T, db *sql.DB, zoneID uuid.UUID) []string {
	t.Helper()
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	var out []string
	for _, rec := range records {
		if rec.Type == "NS" && rec.Name == "@" {
			out = append(out, rec.Content)
		}
	}
	sort.Strings(out)
	return out
}

func zoneCount(t *testing.T, db *sql.DB, domainID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_zones WHERE domain_id = $1`, domainID).Scan(&n))
	return n
}

var fleetTestNS = []string{"ns1.fleet.test.", "ns2.fleet.test."}

func TestZoneCreatorPublishesFleetNameservers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain := seedZoneCreatorDomain(t, db)
	creator := service.NewZoneCreator(db)

	zone, err := creator.EnsureZone(t.Context(), domain)
	require.NoError(t, err)
	require.Equal(t, fleetTestNS, []string(zone.Nameservers))
	require.Equal(t, fleetTestNS, apexNS(t, db, zone.ID))
	require.Equal(t, domain.ID, zone.DomainID)
	require.Equal(t, models.DnsZoneStatusActive, zone.Status)
	require.Equal(t, "admin."+domain.Name+".", zone.AdminEmail)
	require.Equal(t, int64(1), zone.Serial)
	require.Equal(t, 3600, zone.Refresh)
	require.Equal(t, 900, zone.Retry)
	require.Equal(t, 1209600, zone.Expire)
	require.Equal(t, 300, zone.MinimumTTL)

	// An existing zone keeps what it publishes when the setting changes.
	useFleetNameservers(t, "ns9.other.test")
	again, err := creator.EnsureZone(t.Context(), domain)
	require.NoError(t, err)
	require.Equal(t, zone.ID, again.ID)
	require.Equal(t, fleetTestNS, []string(again.Nameservers))
	require.Equal(t, fleetTestNS, apexNS(t, db, zone.ID))
}

func TestZoneCreatorUnsetSettingCreatesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t)
	domain := seedZoneCreatorDomain(t, db)

	zone, err := service.NewZoneCreator(db).EnsureZone(t.Context(), domain)
	require.ErrorIs(t, err, service.ErrFleetNameserversUnset)
	require.Nil(t, zone)
	require.Zero(t, zoneCount(t, db, domain.ID))
}

func TestZoneCreatorConcurrentCreatesOneZone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain := seedZoneCreatorDomain(t, db)
	creator := service.NewZoneCreator(db)

	const callers = 20
	ids := make([]uuid.UUID, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			<-start
			zone, err := creator.EnsureZone(t.Context(), domain)
			errs[i] = err
			if zone != nil {
				ids[i] = zone.ID
			}
		})
	}
	close(start)
	wg.Wait()

	for i := range callers {
		require.NoError(t, errs[i], "caller %d", i)
		require.Equal(t, ids[0], ids[i], "caller %d got a different zone", i)
	}
	require.Equal(t, 1, zoneCount(t, db, domain.ID))
	require.Equal(t, fleetTestNS, apexNS(t, db, ids[0]))
}

// The zone and its apex NS commit together: a failed NS insert leaves no
// zone behind that publishes no nameservers.
func TestZoneCreatorRollsBackZoneWhenNSInsertFails(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	// PostgreSQL rejects a NUL byte in text, so the second NS insert fails.
	useFleetNameservers(t, "ns1.fleet.test", "bad\x00name.test")
	domain := seedZoneCreatorDomain(t, db)

	_, err := service.NewZoneCreator(db).EnsureZone(t.Context(), domain)
	require.Error(t, err)
	require.Zero(t, zoneCount(t, db, domain.ID))
}

func TestDNSHooksDomainCreatedUsesFleetNameservers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain := seedZoneCreatorDomain(t, db)
	events := service.NewEventDispatcher()
	zones := repo.NewDnsZoneRepo(db)
	service.RegisterDNSHooks(events, zones, repo.NewDnsRecordRepo(db), repo.NewDomainRepo(db),
		repo.NewNodeRepo(db), repo.NewAccountRepo(db), service.NewZoneCreator(db))

	events.Emit(t.Context(), service.Event{Type: service.EventDomainCreated, AccountID: domain.AccountID, Domain: domain})

	zone, err := zones.FindByDomainID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.NotNil(t, zone)
	require.Equal(t, fleetTestNS, []string(zone.Nameservers))
	require.Equal(t, fleetTestNS, apexNS(t, db, zone.ID))
}

func TestDNSHooksUnsetFleetNameserversLogsAndCreatesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t)
	domain := seedZoneCreatorDomain(t, db)
	events := service.NewEventDispatcher()
	service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db), repo.NewDomainRepo(db),
		repo.NewNodeRepo(db), repo.NewAccountRepo(db), service.NewZoneCreator(db))

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	events.Emit(t.Context(), service.Event{Type: service.EventDomainCreated, AccountID: domain.AccountID, Domain: domain})

	require.Zero(t, zoneCount(t, db, domain.ID))
	require.Contains(t, logs.String(), "fleet nameservers are not configured")
	require.Contains(t, logs.String(), domain.Name)
}

func TestZoneCreatorRefusesLongLegacyDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain := seedZoneCreatorDomain(t, db)
	domain.Name = domainnametest.OfLength("legacy"+uuid.NewString()[:8], 235)
	_, err := db.Exec(`UPDATE domains SET name=$1 WHERE id=$2`, domain.Name, domain.ID)
	require.NoError(t, err)
	zone, err := service.NewZoneCreator(db).EnsureZone(t.Context(), domain)
	require.ErrorIs(t, err, service.ErrDomainNameTooLong)
	require.Nil(t, zone)
	require.Zero(t, zoneCount(t, db, domain.ID))
}

func TestZoneCreatorKeepsExistingLongLegacyZone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain := seedZoneCreatorDomain(t, db)
	creator := service.NewZoneCreator(db)
	zone, err := creator.EnsureZone(t.Context(), domain)
	require.NoError(t, err)
	domain.Name = domainnametest.OfLength("legacy"+uuid.NewString()[:8], 235)
	_, err = db.Exec(`UPDATE domains SET name=$1 WHERE id=$2`, domain.Name, domain.ID)
	require.NoError(t, err)
	again, err := creator.EnsureZone(t.Context(), domain)
	require.NoError(t, err)
	require.Equal(t, zone.ID, again.ID)
}
