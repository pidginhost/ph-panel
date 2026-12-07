package account_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Editing a record the mail DNS automation published hands it to the
// tenant: the row loses its managed flag, so the next mail DNS pass
// (mailbox create, Push Config) leaves the tenant's policy alone.
func TestUpdateDNSRecordTakesOverManagedRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test")
	router := ownershipTestRouter(db)
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)

	requireStatus(t, doJSON(t, router, token, "GET", "/domains/"+domainID+"/dns/records", ""), http.StatusOK)
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(domainID))
	require.NoError(t, err)
	require.NotNil(t, zone)

	records := repo.NewDnsRecordRepo(db)
	dmarc := &models.DnsRecord{
		ZoneID: zone.ID, Type: "TXT", Name: "_dmarc", TTL: 3600, Managed: true,
		Content: `"v=DMARC1; p=none; rua=mailto:dmarc-reports@example.com; aspf=r; adkim=r; fo=1"`,
	}
	require.NoError(t, records.Create(t.Context(), dmarc))

	body := `{"type":"TXT","name":"_dmarc","content":"\"v=DMARC1; p=reject\"","ttl":3600}`
	requireStatus(t, doJSON(t, router, token, "PUT", "/domains/"+domainID+"/dns/records/"+dmarc.ID.String(), body), http.StatusOK)

	got, err := records.FindByID(t.Context(), dmarc.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, `"v=DMARC1; p=reject"`, got.Content)
	require.False(t, got.Managed, "a tenant edit must hand the record over to the tenant")
}
