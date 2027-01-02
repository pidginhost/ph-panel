package servicev1

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestServiceNameserverZoneCannotBeRemoved(t *testing.T) {
	f := newSiteFixture(t)
	account := f.ensure(t, "ns", "owner", 2)
	site := "/accounts/ns/sites/" + f.domain
	f.call(t, "PUT", site, "{}", 200)
	f.call(t, "PUT", "/accounts/ns/sites/other-"+f.domain, "{}", 200)
	// The panel never makes a zone for a static site by itself.
	_, err := f.db.Exec(`WITH z AS (INSERT INTO dns_zones (domain_id) SELECT id FROM domains WHERE name=$1 RETURNING id)
		INSERT INTO dns_records (zone_id, type, name, content, ttl) SELECT id, 'A', 'ns1', '192.0.2.10', 3600 FROM z`, f.domain)
	require.NoError(t, err)

	settings := repo.NewSystemSettingsRepo(f.db)
	prev, err := settings.Get(t.Context(), service.FleetNameserversKey)
	require.NoError(t, err)
	setFleet := func(name string) {
		t.Helper()
		_, err := f.db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.FleetNameserversKey,
			`{"version":1,"revision":1,"entries":[{"name":"`+name+`","node_id":"`+uuid.NewString()+`"}]}`)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, err := f.db.Exec(`DELETE FROM system_settings WHERE key=$1`, service.FleetNameserversKey)
		require.NoError(t, err)
		if prev != "" {
			_, err = f.db.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, prev)
			require.NoError(t, err)
		}
	})
	setFleet("ns1." + f.domain)
	removed := 0
	f.handler.events.On(service.EventDomainDeleted, func(context.Context, service.Event) { removed++ })

	for _, path := range []string{site, "/accounts/ns"} {
		w := f.call(t, "DELETE", path, "", 409)
		require.Contains(t, w.Body.String(), `"zone_holds_nameservers"`)
	}
	require.Zero(t, removed, "the node was told to remove a kept site")
	var records, removals, queued int
	var held bool
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM dns_records r JOIN dns_zones z ON z.id=r.zone_id
		JOIN domains d ON d.id=z.domain_id AND d.status='active' WHERE d.account_id=$1`, account).Scan(&records))
	require.Equal(t, 1, records)
	require.NoError(t, f.db.QueryRow(`SELECT billing_hold FROM accounts WHERE id=$1`, account).Scan(&held))
	require.False(t, held)
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM service_accounts WHERE account_id=$1 AND (operation<>'' OR wanted='removed')`, account).Scan(&queued))
	require.Zero(t, queued, "nothing is queued for the node")
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM service_removals WHERE client_id=$1`, f.client.ID).Scan(&removals))
	require.Zero(t, removals, "a refusal does not use up the removal limit")

	f.call(t, "DELETE", "/accounts/ns/sites/other-"+f.domain, "", 204)
	// The parent of a nameserver's name alone can go.
	_, err = f.db.Exec(`DELETE FROM dns_records WHERE name='ns1' AND zone_id=(SELECT z.id FROM dns_zones z JOIN domains d ON d.id=z.domain_id WHERE d.name=$1)`, f.domain)
	require.NoError(t, err)
	f.call(t, "DELETE", site, "", 204)
	require.Equal(t, 2, removed)
	f.call(t, "DELETE", "/accounts/ns", "", 202)
}
