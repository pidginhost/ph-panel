package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestDNSHooksMailPolicyNonePrunesWithoutAgentOrNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "disable-sts-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MTASTSMode:   models.MTASTSModeNone,
	}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM domains WHERE id=$1", domain.ID)
	})

	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{
		DomainID:   domain.ID,
		Status:     models.DnsZoneStatusActive,
		AdminEmail: "admin." + domain.Name + ".",
		Serial:     1,
		Refresh:    3600,
		Retry:      900,
		Expire:     604800,
		MinimumTTL: 300,
	}
	require.NoError(t, zones.Create(t.Context(), zone))

	records := repo.NewDnsRecordRepo(db)
	for _, rec := range []models.DnsRecord{
		{ZoneID: zone.ID, Type: "A", Name: "mta-sts", Content: "203.0.113.10", TTL: 3600, Managed: true},
		{ZoneID: zone.ID, Type: "TXT", Name: "_mta-sts", Content: `"v=STSv1; id=old"`, TTL: 3600, Managed: true},
		{ZoneID: zone.ID, Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=mailto:postmaster@example.test"`, TTL: 3600, Managed: true},
	} {
		record := rec
		require.NoError(t, records.Create(t.Context(), &record))
	}

	events := service.NewEventDispatcher()
	dnsHooks := service.RegisterDNSHooks(events, zones, records, domains, repo.NewNodeRepo(db), repo.NewAccountRepo(db), service.NewZoneCreator(db))
	mailDNS := service.NewMailDNSAutoConfig(nil, domains, repo.NewAccountRepo(db), zones, records, repo.NewNodeRepo(db), events, quietLogger(), "https://panel.example.test")
	dnsHooks.WithMailDNS(mailDNS)

	dnsChanged := make(chan service.Event, 1)
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		dnsChanged <- e
	})

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainMailPolicyChanged,
		AccountID: accountID,
		Domain:    domain,
	})

	select {
	case e := <-dnsChanged:
		require.Equal(t, accountID, e.AccountID)
		require.NotNil(t, e.Domain)
		require.Equal(t, domain.ID, e.Domain.ID)
	case <-time.After(2 * time.Second):
		t.Fatal("MTA-STS disable did not emit DNS change")
	}

	got, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var keptTLSRPT bool
	for _, rec := range got {
		require.NotContains(t, []string{"mta-sts", "_mta-sts"}, rec.Name)
		if rec.Name == "_smtp._tls" {
			keptTLSRPT = true
		}
	}
	require.True(t, keptTLSRPT, "TLS-RPT record should remain")
}

func TestDNSHooksRemoteMailRoutingPrunesWithoutAgentOrNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "remote-sts-prune-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MailRouting:  models.DomainMailRoutingRemote,
		MTASTSMode:   models.MTASTSModeEnforce,
	}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM domains WHERE id=$1", domain.ID)
	})

	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{
		DomainID:   domain.ID,
		Status:     models.DnsZoneStatusActive,
		AdminEmail: "admin." + domain.Name + ".",
		Serial:     1,
		Refresh:    3600,
		Retry:      900,
		Expire:     604800,
		MinimumTTL: 300,
	}
	require.NoError(t, zones.Create(t.Context(), zone))

	records := repo.NewDnsRecordRepo(db)
	for _, rec := range []models.DnsRecord{
		{ZoneID: zone.ID, Type: "A", Name: "mta-sts", Content: "203.0.113.10", TTL: 3600, Managed: true},
		{ZoneID: zone.ID, Type: "TXT", Name: "_mta-sts", Content: `"v=STSv1; id=old"`, TTL: 3600, Managed: true},
		{ZoneID: zone.ID, Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=mailto:postmaster@example.test"`, TTL: 3600, Managed: true},
	} {
		record := rec
		require.NoError(t, records.Create(t.Context(), &record))
	}

	events := service.NewEventDispatcher()
	dnsHooks := service.RegisterDNSHooks(events, zones, records, domains, repo.NewNodeRepo(db), repo.NewAccountRepo(db), service.NewZoneCreator(db))
	mailDNS := service.NewMailDNSAutoConfig(nil, domains, repo.NewAccountRepo(db), zones, records, repo.NewNodeRepo(db), events, quietLogger(), "https://panel.example.test")
	dnsHooks.WithMailDNS(mailDNS)

	dnsChanged := make(chan service.Event, 1)
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		dnsChanged <- e
	})

	events.Emit(t.Context(), service.Event{
		Type:      service.EventDomainMailPolicyChanged,
		AccountID: accountID,
		Domain:    domain,
	})

	select {
	case e := <-dnsChanged:
		require.Equal(t, accountID, e.AccountID)
		require.NotNil(t, e.Domain)
		require.Equal(t, domain.ID, e.Domain.ID)
	case <-time.After(2 * time.Second):
		t.Fatal("remote-routed MTA-STS prune did not emit DNS change")
	}

	got, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var keptTLSRPT bool
	for _, rec := range got {
		require.NotContains(t, []string{"mta-sts", "_mta-sts"}, rec.Name)
		if rec.Name == "_smtp._tls" {
			keptTLSRPT = true
		}
	}
	require.True(t, keptTLSRPT, "TLS-RPT record should remain")
}
