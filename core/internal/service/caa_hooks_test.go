package service_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// panelCAARows returns the zone's managed CAA contents and its tenant CAA
// rows. The operator's extra issuers are installation-wide, so callers
// check for the default rows rather than the whole set.
func panelCAARows(t *testing.T, records *repo.DnsRecordRepo, zoneID uuid.UUID) (managed, tenant []string) {
	t.Helper()
	all, err := records.ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	for _, r := range all {
		if r.Type != "CAA" {
			continue
		}
		if r.Managed {
			managed = append(managed, r.Name+" "+r.Content)
		} else {
			tenant = append(tenant, r.Name+" "+r.Content)
		}
	}
	return managed, tenant
}

var defaultCAARows = []string{`@ 0 issue "letsencrypt.org"`, `@ 0 issue "sectigo.com"`}

// A new domain's zone gets the panel's CAA rows next to its default
// records, also for an account not yet placed on a node.
func TestDomainCreatedSeedsCAARecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test")

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    seedBandwidthAccount(t, db, 1000, nil),
		Name:         "caa-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })
	assert.True(t, domain.CAAEnabled, "on by default")

	events := service.NewEventDispatcher()
	records := repo.NewDnsRecordRepo(db)
	hooks := service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(db), records, domains, repo.NewNodeRepo(db),
		repo.NewAccountRepo(db), service.NewZoneCreator(db))
	hooks.WithCAA(service.NewCAAService(db, events))
	events.Emit(t.Context(), service.Event{Type: service.EventDomainCreated, AccountID: domain.AccountID, Domain: domain})

	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.NotNil(t, zone)
	managed, tenant := panelCAARows(t, records, zone.ID)
	assert.Subset(t, managed, defaultCAARows)
	assert.Empty(t, tenant)
}

// Turning the setting off removes the panel's rows and bumps the serial;
// turning it on adds them back.
func TestCAAToggle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	caa := service.NewCAAService(f.db, f.events)
	_, changed, err := caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	require.True(t, changed)
	managed, _ := panelCAARows(t, f.records, f.zone.ID)
	require.Subset(t, managed, defaultCAARows)

	require.NoError(t, f.domains.SetCAAEnabled(t.Context(), f.domain.ID, false))
	before := mustZone(t, f).Serial
	domain, changed, err := caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.False(t, domain.CAAEnabled)
	managed, _ = panelCAARows(t, f.records, f.zone.ID)
	assert.Empty(t, managed)
	assert.Greater(t, mustZone(t, f).Serial, before)

	_, changed, err = caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	assert.False(t, changed, "a second pass changes nothing")

	require.NoError(t, f.domains.SetCAAEnabled(t.Context(), f.domain.ID, true))
	_, changed, err = caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	assert.True(t, changed)
	managed, _ = panelCAARows(t, f.records, f.zone.ID)
	assert.Subset(t, managed, defaultCAARows)
}

// A domain with its own apex CAA gets no panel rows, and toggling the
// setting leaves the tenant's rows alone.
func TestCAATenantApexRecordsWin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	caa := service.NewCAAService(f.db, f.events)
	_, _, err := caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	f.seed(t, models.DnsRecord{Type: "CAA", Name: "@", Content: `0 issue "digicert.com"`, TTL: 300})

	_, changed, err := caa.ReconcileDomain(t.Context(), f.domain.ID)
	require.NoError(t, err)
	assert.True(t, changed, "the panel rows give way to the tenant's")
	managed, tenant := panelCAARows(t, f.records, f.zone.ID)
	assert.Empty(t, managed)
	assert.Equal(t, []string{`@ 0 issue "digicert.com"`}, tenant)

	for _, enabled := range []bool{false, true} {
		require.NoError(t, f.domains.SetCAAEnabled(t.Context(), f.domain.ID, enabled))
		_, changed, err := caa.ReconcileDomain(t.Context(), f.domain.ID)
		require.NoError(t, err)
		assert.False(t, changed)
		managed, tenant := panelCAARows(t, f.records, f.zone.ID)
		assert.Empty(t, managed)
		assert.Equal(t, []string{`@ 0 issue "digicert.com"`}, tenant)
	}
}

func mustZone(t *testing.T, f *apexFixture) *models.DnsZone {
	t.Helper()
	zone, err := f.zones.FindByID(t.Context(), f.zone.ID)
	require.NoError(t, err)
	return zone
}

func TestCAAWaitsForAgentUpgrade(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	ctx := t.Context()
	caa := service.NewCAAService(f.db, f.events)
	for _, version := range []string{"v1.2.99", "1.3.0-rc.1", "v1.3.0", "1.10.0"} {
		_, err := f.db.Exec(`INSERT INTO node_health(node_id, received_at, agent_version) VALUES ($1, now(), $2)
			ON CONFLICT (node_id) DO UPDATE SET agent_version=EXCLUDED.agent_version`, f.oldNodeID, version)
		require.NoError(t, err)
		_, _, err = caa.Reconcile(ctx, f.zone.ID)
		require.NoError(t, err)
		managed, _ := panelCAARows(t, f.records, f.zone.ID)
		if version == "v1.2.99" || version == "1.3.0-rc.1" {
			assert.Empty(t, managed, version)
		} else {
			assert.Subset(t, managed, defaultCAARows, version)
		}
	}
}
