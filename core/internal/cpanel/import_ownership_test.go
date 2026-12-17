package cpanel

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// An import the owner runs verifies the domains it creates. Any other
// import leaves them unverified but still creates every mailbox, so their
// mail turns on as each domain verifies.
func TestImporter_TrustDecidesDomainOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()
	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	require.NoError(t, err)

	for _, trust := range []bool{true, false} {
		cleanupJdoe(t, db)
		ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
		im := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))
		res, err := im.Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true, TrustDomains: trust})
		require.NoError(t, err)
		accountID := *res.AccountID
		want := 0
		if trust {
			want = 3
		}
		require.Equal(t, want, countRows(t, db, `SELECT count(*) FROM domains WHERE account_id=$1
			AND ownership_verified_via='import' AND name IN ('example.com', 'blog.example.net', 'parked.example.org')`, accountID))
		require.Equal(t, 3-want, countRows(t, db, `SELECT count(*) FROM domains WHERE account_id=$1
			AND ownership_verified_at IS NULL`, accountID))
		require.Equal(t, 2, countRows(t, db, `SELECT count(*) FROM email_accounts WHERE account_id=$1`, accountID))
		cleanup()
	}
}

// The runner trusts an import's domains only when the owner created the job.
func TestApplyingTrustsOnlyOwnerJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx := context.Background()
	jobs := repo.NewCpanelMigrationRepo(db)
	plan := &MigrationPlan{Username: "jdoe", MainDomain: "example.com"}
	encoded, err := json.Marshal(plan)
	require.NoError(t, err)

	for _, role := range []string{models.RoleOwner, models.RoleReseller} {
		cleanupJdoe(t, db)
		owner, node, cleanup := seedImportOwnerAndNode(t, db)
		creator := owner
		if role == models.RoleReseller {
			creator = uuid.New()
			_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, parent_id)
				VALUES ($1, $2, $3, 'x', 'reseller', $4)`,
				creator, "imp-res-"+uuid.NewString()[:8], "imp-res-"+uuid.NewString()[:8]+"@imp.test", owner)
			require.NoError(t, err)
		}
		job := &models.CpanelMigration{CreatedBy: creator, ResellerID: creator, NodeID: &node,
			SourceKind: models.CpanelMigrationSourceUpload, Phase: models.CpanelMigrationPhaseApplying,
			Status: models.CpanelMigrationStatusRunning}
		require.NoError(t, jobs.Insert(ctx, job))
		require.NoError(t, jobs.AttachPlan(ctx, job.ID, encoded))
		job.PlanJSON = encoded
		svc := NewMigrationService(MigrationDeps{Store: jobs, Keyring: testKeyring(t),
			Importer: NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil))})
		require.NoError(t, svc.importAccount(ctx, job))
		var via string
		require.NoError(t, db.QueryRow(`SELECT COALESCE(ownership_verified_via, '') FROM domains
			WHERE account_id=$1 AND name='example.com'`, TenantIDForJob(job.ID)).Scan(&via))
		if role == models.RoleOwner {
			require.Equal(t, models.OwnershipViaImport, via)
		} else {
			require.Empty(t, via)
		}
		_, err = db.Exec(`DELETE FROM cpanel_migrations WHERE id=$1`, job.ID)
		require.NoError(t, err)
		cleanupJdoe(t, db)
		if creator != owner {
			_, err = db.Exec(`DELETE FROM users WHERE id=$1`, creator)
			require.NoError(t, err)
		}
		cleanup()
	}
}
