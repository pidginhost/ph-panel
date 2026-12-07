package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainDocumentRootCannotRestoreDeletedClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{AccountID: owner, Name: "stale-" + uuid.NewString()[:8] + ".example",
		Type: models.DomainTypeAddon, Status: models.StatusActive, DocumentRoot: "public_html"}
	require.NoError(t, domains.Create(t.Context(), domain))
	require.NoError(t, domains.Delete(t.Context(), domain.ID))
	domain.DocumentRoot = "new_root"
	require.ErrorIs(t, domains.SetDocumentRoot(t.Context(), domain.ID, domain.DocumentRoot), sql.ErrNoRows)
	stored, err := domains.FindByID(t.Context(), domain.ID)
	require.NoError(t, err)
	require.Equal(t, models.DomainStatusDeleted, stored.Status)
	require.Equal(t, "public_html", stored.DocumentRoot)
}
