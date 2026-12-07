package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainDirectoryIndexRuleRepoFindByIDMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	rules := repo.NewDomainDirectoryIndexRuleRepo(db)
	got, err := rules.FindByID(t.Context(), uuid.New())
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestDomainDirectoryIndexRuleRepoRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	ctx := t.Context()

	domains := repo.NewDomainRepo(db)
	dom := &models.Domain{
		AccountID:    accountID,
		Name:         "diridx-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(ctx, dom))

	rules := repo.NewDomainDirectoryIndexRuleRepo(db)

	got, err := rules.ListByDomain(ctx, dom.ID)
	require.NoError(t, err)
	assert.Empty(t, got)

	r1 := &models.DomainDirectoryIndexRule{AccountID: accountID, DomainID: dom.ID, Path: "/downloads", Mode: "enabled"}
	require.NoError(t, rules.Create(ctx, r1))
	assert.NotEqual(t, uuid.Nil, r1.ID)
	r2 := &models.DomainDirectoryIndexRule{AccountID: accountID, DomainID: dom.ID, Path: "/private", Mode: "disabled"}
	require.NoError(t, rules.Create(ctx, r2))

	got, err = rules.ListByDomain(ctx, dom.ID)
	require.NoError(t, err)
	require.Len(t, got, 2)
	// Ordered by path.
	assert.Equal(t, "/downloads", got[0].Path)
	assert.Equal(t, "enabled", got[0].Mode)
	assert.Equal(t, "/private", got[1].Path)
	assert.Equal(t, "disabled", got[1].Mode)

	n, err := rules.CountByDomain(ctx, dom.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	found, err := rules.FindByID(ctx, r1.ID)
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, "/downloads", found.Path)

	require.NoError(t, rules.Delete(ctx, r1.ID))
	missing, err := rules.FindByID(ctx, r1.ID)
	require.NoError(t, err)
	assert.Nil(t, missing)
	require.ErrorIs(t, rules.Delete(ctx, r1.ID), sql.ErrNoRows)
}

func TestDomainDirectoryIndexRuleRepoRejectsDuplicatePath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	ctx := t.Context()

	domains := repo.NewDomainRepo(db)
	dom := &models.Domain{
		AccountID:    accountID,
		Name:         "diridx-dup-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(ctx, dom))

	rules := repo.NewDomainDirectoryIndexRuleRepo(db)
	require.NoError(t, rules.Create(ctx, &models.DomainDirectoryIndexRule{AccountID: accountID, DomainID: dom.ID, Path: "/downloads", Mode: "enabled"}))
	err := rules.Create(ctx, &models.DomainDirectoryIndexRule{AccountID: accountID, DomainID: dom.ID, Path: "/downloads", Mode: "disabled"})
	require.Error(t, err, "UNIQUE(domain_id, path) must reject a duplicate path")
}
