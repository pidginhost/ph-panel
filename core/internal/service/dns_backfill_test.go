package service_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// A domain added while the fleet nameservers are unset gets no zone. Saving
// the list gives it the zone and default records the domain-created hook
// would have made, and pushes it; saving again adds nothing.
func TestSavingFleetNameserversBackfillsZonelessDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t)

	nodes := repo.NewNodeRepo(db)
	node := &models.Node{
		Name: "backfill-" + uuid.NewString()[:8], Hostname: "backfill.example.test", IPAddress: "203.0.113.40",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://backfill.example.test:9443",
		DNSEnabled: true,
	}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    seedBandwidthAccountOnNode(t, db, node.ID, 1000, nil),
		Name:         "backfill-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })

	events := service.NewEventDispatcher()
	service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db), domains, nodes,
		repo.NewAccountRepo(db), service.NewZoneCreator(db))
	var mu sync.Mutex
	pushed := 0
	var publishedRecords []string
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		if e.Domain != nil && e.Domain.ID == domain.ID {
			mu.Lock()
			defer mu.Unlock()
			pushed++
			zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), domain.ID)
			require.NoError(t, err)
			require.NotNil(t, zone)
			publishedRecords = zoneRecords(t, db, zone.ID)
		}
	})
	pushes := func() int {
		mu.Lock()
		defer mu.Unlock()
		return pushed
	}

	events.Emit(t.Context(), service.Event{Type: service.EventDomainCreated, AccountID: domain.AccountID, Domain: domain})
	require.Zero(t, zoneCount(t, db, domain.ID), "no zone while the nameservers are unset")
	subdomains := repo.NewSubdomainRepo(db)
	live := &models.Subdomain{DomainID: domain.ID, AccountID: domain.AccountID, Prefix: "shop", DocumentRoot: "public_html/shop", Status: models.DomainStatusActive}
	removed := &models.Subdomain{DomainID: domain.ID, AccountID: domain.AccountID, Prefix: "removed", DocumentRoot: "public_html/removed", Status: models.DomainStatusActive}
	for _, sub := range []*models.Subdomain{live, removed} {
		require.NoError(t, subdomains.Create(t.Context(), sub))
		events.Emit(t.Context(), service.Event{Type: service.EventSubdomainCreated, AccountID: domain.AccountID, Subdomain: sub})
	}
	require.NoError(t, subdomains.Delete(t.Context(), removed.ID))
	require.Zero(t, zoneCount(t, db, domain.ID), "subdomains do not create a zone while nameservers are unset")

	fleet := service.NewFleetNameserverService(repo.NewSystemSettingsRepo(db), nodes, nil).WithEvents(events)
	entries := []service.FleetNameserver{{Name: "ns1.fleet.test", NodeID: node.ID}}
	_, _, err := fleet.Save(t.Context(), entries)
	require.NoError(t, err)

	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.NotNil(t, zone, "saving the nameservers creates the missing zone")
	want := []string{"A @ 203.0.113.40", "A shop 203.0.113.40", "A www 203.0.113.40", "NS @ ns1.fleet.test."}
	require.Equal(t, want, zoneRecords(t, db, zone.ID))
	require.Equal(t, 1, pushes(), "the complete backfilled zone is pushed once")
	mu.Lock()
	require.Equal(t, want, publishedRecords, "the push includes the subdomain address")
	mu.Unlock()
	firstPushes := pushes()
	serial := zone.Serial

	_, _, err = fleet.Save(t.Context(), entries)
	require.NoError(t, err)
	require.Equal(t, 1, zoneCount(t, db, domain.ID))
	require.Equal(t, want, zoneRecords(t, db, zone.ID), "a second save adds nothing")
	events.Emit(t.Context(), service.Event{Type: service.EventSubdomainCreated, AccountID: domain.AccountID, Subdomain: live})
	require.Equal(t, want, zoneRecords(t, db, zone.ID), "replaying the creation hook does not duplicate the backfilled record")
	zone, err = repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.Equal(t, serial, zone.Serial, "idempotent runs do not change the serial")
	require.Equal(t, firstPushes, pushes(), "idempotent runs do not push again")
}

// Starting an apply job runs the same backfill, so a domain whose
// backfill was missed still gets its zone.
func TestNSApplyStartBackfillsZonelessDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t)
	nodeID := env.node(t, "203.0.113.41", "")
	domain := &models.Domain{
		AccountID:    seedBandwidthAccountOnNode(t, env.db, nodeID, 1000, nil),
		Name:         "backfill-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	domains := repo.NewDomainRepo(env.db)
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = env.db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })
	service.RegisterDNSHooks(env.events, repo.NewDnsZoneRepo(env.db), repo.NewDnsRecordRepo(env.db), domains,
		repo.NewNodeRepo(env.db), repo.NewAccountRepo(env.db), service.NewZoneCreator(env.db))
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")

	_, err := env.service("runner-a").Start(t.Context(), "tester")
	require.NoError(t, err)

	zone, err := repo.NewDnsZoneRepo(env.db).FindByDomainID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.NotNil(t, zone)
	require.Equal(t, []string{"A @ 203.0.113.41", "A www 203.0.113.41", "NS @ ns1.fleet.test.", "NS @ ns2.fleet.test."},
		zoneRecords(t, env.db, zone.ID))
	require.Equal(t, 1, env.emits(domain.ID))
}
