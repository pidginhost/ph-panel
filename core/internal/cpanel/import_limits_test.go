package cpanel

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestImporterEnforcesPlanCountLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	for _, tc := range []struct {
		resource string
		query    string
		limit    func(*models.Plan)
	}{
		{"domain", `SELECT count(*) FROM domains WHERE account_id=$1`, func(p *models.Plan) { p.MaxDomains = 1 }},
		{"parked domain", `SELECT count(*) FROM domains WHERE account_id=$1 AND type='parked'`, func(p *models.Plan) { p.MaxParkedDomains = 1 }},
		{"subdomain", `SELECT count(*) FROM subdomains WHERE account_id=$1`, func(p *models.Plan) { p.MaxSubdomains = 1 }},
		{"database", `SELECT count(*) FROM databases WHERE account_id=$1`, func(p *models.Plan) { p.MaxDatabases = 1 }},
		{"database user", `SELECT count(*) FROM database_users WHERE account_id=$1`, func(p *models.Plan) { p.MaxDatabaseUsers = 1 }},
		{"email account", `SELECT count(*) FROM email_accounts WHERE account_id=$1`, func(p *models.Plan) { p.MaxEmailAccounts = 1 }},
		{"email forwarder", `SELECT count(*) FROM email_forwarders WHERE account_id=$1`, func(p *models.Plan) { p.MaxEmailForwarders = 1 }},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			cleanupJdoe(t, db)
			ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
			plan := &models.Plan{Name: "import-limit-" + uuid.NewString()}
			tc.limit(plan)
			require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
			t.Cleanup(func() {
				cleanup()
				_, err := db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
				require.NoError(t, err)
			})
			archive, err := Parse(bytes.NewReader(sampleArchive(t)))
			require.NoError(t, err)
			archive.Domains = append(archive.Domains,
				DomainEntry{Name: "second-parked.test", Type: DomainParked},
				DomainEntry{Name: "second.example.com", Type: DomainSubdomain})
			archive.Forwarders = append(archive.Forwarders, ForwarderEntry{Source: "second@example.com", Destination: "outside@example.net"})
			res, err := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil)).Import(t.Context(), archive, ImportOptions{
				ResellerID: ownerID, NodeID: &nodeID, PlanID: &plan.ID, Apply: true,
			})
			require.ErrorContains(t, err, "resource error(s)")
			require.NotNil(t, res)
			require.NotNil(t, res.AccountID)
			require.Equal(t, 1, countRows(t, db, tc.query, *res.AccountID))
			var refusals int
			for _, action := range res.Actions {
				if action.Status == "error" && action.Detail == fmt.Sprintf("%s limit reached (1/1)", tc.resource) {
					refusals++
				}
			}
			require.Positive(t, refusals, "the import must report why resources were refused: %+v", res.Actions)
		})
	}
}
