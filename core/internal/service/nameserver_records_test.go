package service_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// setNameservers makes names the fleet nameservers, or clears the setting.
func setNameservers(t *testing.T, db *sql.DB, names ...string) {
	t.Helper()
	settings := repo.NewSystemSettingsRepo(db)
	prev, err := settings.Get(t.Context(), service.FleetNameserversKey)
	require.NoError(t, err)
	write := func(value string) error {
		if value == "" {
			_, err := db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
			return err
		}
		_, err := db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.FleetNameserversKey, value)
		return err
	}
	t.Cleanup(func() { assert.NoError(t, write(prev)) })
	value := ""
	if len(names) > 0 {
		value = `{"version":1,"revision":1,"entries":[`
		for i, name := range names {
			if i > 0 {
				value += ","
			}
			value += `{"name":"` + name + `","node_id":"` + uuid.NewString() + `"}`
		}
		value += `]}`
	}
	require.NoError(t, write(value))
}

func TestIsNameserverRecord(t *testing.T) {
	const zone = "phost.example"
	owners := map[string]bool{"ns1.phost.example": true, "ns2.phost.example": true}
	for _, name := range []string{
		"ns1", "NS1", "ns1.phost.example.", "NS1.PHOST.EXAMPLE.", "ns1.phost.example", "ns2",
		// Other spellings the nameserver reads as the same name.
		`\110s1`, `\n\s1`, "ｎｓ1",
	} {
		assert.True(t, service.IsNameserverRecord(owners, name, zone), name)
	}
	assert.True(t, service.IsNameserverRecord(owners, "ns1", "PHOST.example."), "zone spelling")
	for _, name := range []string{"@", "", zone + ".", "www", "ns3", "ns1.sub", "xns1", "ns1.other.example."} {
		assert.False(t, service.IsNameserverRecord(owners, name, zone), name)
	}
	assert.False(t, service.IsNameserverRecord(nil, "ns1", zone), "fleet unset")
	// Domain rows that predate name validation.
	assert.True(t, service.IsNameserverRecord(owners, "ns1", " phost.example "), "zone with whitespace")
	idn := map[string]bool{"ns1.xn--bcher-kva.example": true}
	for _, name := range []string{"ns1", "ns1.bücher.example.", "ns1.xn--bcher-kva.example."} {
		assert.True(t, service.IsNameserverRecord(idn, name, "Bücher.example"), name)
	}
	assert.True(t, service.IsNameserverRecord(map[string]bool{zone: true}, "@", zone), "a nameserver named as the zone")
}

func TestFleetNameserverOwners(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	setNameservers(t, db)
	owners, err := service.FleetNameserverOwners(t.Context(), db, "phost.example")
	require.NoError(t, err)
	require.Empty(t, owners)

	setNameservers(t, db, "NS1.phost.example.", "ns2.phost.example", "ns3.notphost.example", "ns4.example")
	owners, err = service.FleetNameserverOwners(t.Context(), db, "PHOST.example.")
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"ns1.phost.example": true, "ns2.phost.example": true}, owners)
	owners, err = service.FleetNameserverOwners(t.Context(), db, " phost.example ")
	require.NoError(t, err)
	require.Len(t, owners, 2, "zone with whitespace")

	setNameservers(t, db, "ns1.xn--bcher-kva.example")
	owners, err = service.FleetNameserverOwners(t.Context(), db, "Bücher.example")
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"ns1.xn--bcher-kva.example": true}, owners)
}

// The panel's own address automation follows the account, while a
// nameserver's address belongs to the node bound to its name.
func TestAddressAutomationLeavesNameserverRecords(t *testing.T) {
	f, _, dedicated := newDedicatedDNSFixture(t)
	setNameservers(t, f.db, "ns1."+f.domain.Name)
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "ns1", TTL: 300, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "ns3", TTL: 300, Content: apexTestOldNodeIP},
	)

	// A subdomain with the nameserver's label neither adds nor removes its
	// addresses.
	sub := &models.Subdomain{DomainID: f.domain.ID, AccountID: f.accountID, Prefix: "ns1", DocumentRoot: "public_html/ns1", Status: models.DomainStatusActive}
	subs := repo.NewSubdomainRepo(f.db)
	require.NoError(t, subs.Create(t.Context(), sub))
	f.events.Emit(t.Context(), service.Event{Type: service.EventSubdomainCreated, AccountID: f.accountID, Subdomain: sub})
	require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, "ns1"))

	_, _, _, err := service.NewAccountService(f.db, nil, f.events).ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, "ns1"), "a dedicated address does not move the nameserver")
	require.Equal(t, []string{"A " + dnsDedicatedV4}, f.addresses(t, "ns3"), "other names follow the account")

	_, err = f.db.Exec(`UPDATE dns_records SET content=$1 WHERE zone_id=$2 AND name='ns1'`, dnsDedicatedV4, f.zone.ID)
	require.NoError(t, err)
	f.events.Emit(t.Context(), service.Event{Type: service.EventSubdomainCreated, AccountID: f.accountID, Subdomain: sub})
	require.Equal(t, []string{"A " + dnsDedicatedV4}, f.addresses(t, "ns1"), "the nameserver gets no IPv6 address of the account")
	require.NoError(t, subs.Delete(t.Context(), sub.ID))
	f.events.Emit(t.Context(), service.Event{Type: service.EventSubdomainDeleted, AccountID: f.accountID, Subdomain: sub})
	require.Equal(t, []string{"A " + dnsDedicatedV4}, f.addresses(t, "ns1"), "removing the subdomain keeps the nameserver")
}

// The node wipes the account on the tenant event, so a refused termination
// must not send it.
func TestNameserverZoneTerminationSendsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	setNameservers(t, f.db, "ns1."+f.domain.Name)
	f.seed(t, models.DnsRecord{Type: "A", Name: "ns1", TTL: 300, Content: apexTestOldNodeIP})
	sent := 0
	f.events.On(service.EventTenantDeleted, func(context.Context, service.Event) { sent++ })
	svc := service.NewAccountService(f.db, nil, f.events)

	require.ErrorIs(t, svc.TerminateAccount(t.Context(), f.accountID), repo.ErrZoneHoldsNameservers)
	require.ErrorIs(t, svc.TerminateRecords(t.Context(), f.accountID, f.oldNodeID), repo.ErrZoneHoldsNameservers)
	require.Zero(t, sent, "the node was told to remove a kept account")
	require.NotNil(t, f.account(t))
	require.Len(t, f.owner(t, "ns1"), 1)

	// The parent of a nameserver's name alone keeps nobody.
	_, err := f.db.Exec(`DELETE FROM dns_records WHERE zone_id=$1 AND name='ns1'`, f.zone.ID)
	require.NoError(t, err)
	require.NoError(t, svc.TerminateRecords(t.Context(), f.accountID, f.oldNodeID))
	acct, err := f.accounts.FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Nil(t, acct)
}
