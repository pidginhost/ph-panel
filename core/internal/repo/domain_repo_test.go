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

func seedDomainRepoAccount(t *testing.T, db *sql.DB) (uuid.UUID, func()) {
	t.Helper()

	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@domain-repo.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@domain-repo.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "repo-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)

	return accountID, func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}
}

func TestDomainRepoCreatePersistsDirectoryIndexMode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()

	domains := repo.NewDomainRepo(db)
	ctx := t.Context()

	withoutMode := &models.Domain{
		AccountID:    accountID,
		Name:         "dir-default-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(ctx, withoutMode))
	assert.Equal(t, models.DirectoryIndexModeDefault, withoutMode.DirectoryIndexMode)

	got, err := domains.FindByID(ctx, withoutMode.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.DirectoryIndexModeDefault, got.DirectoryIndexMode)

	withMode := &models.Domain{
		AccountID:          accountID,
		Name:               "dir-enabled-" + uuid.NewString()[:8] + ".test",
		Type:               models.DomainTypeAddon,
		DocumentRoot:       "public_html",
		Status:             models.DomainStatusActive,
		DirectoryIndexMode: " Enabled ",
	}
	require.NoError(t, domains.Create(ctx, withMode))
	assert.Equal(t, models.DirectoryIndexModeEnabled, withMode.DirectoryIndexMode)

	got, err = domains.FindByID(ctx, withMode.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.DirectoryIndexModeEnabled, got.DirectoryIndexMode)
}

func TestDomainRepoCreatePersistsWAFMode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()

	domains := repo.NewDomainRepo(db)
	ctx := t.Context()

	withoutMode := &models.Domain{
		AccountID:    accountID,
		Name:         "waf-off-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(ctx, withoutMode))
	assert.Equal(t, models.WAFModeOff, withoutMode.WAFMode)

	got, err := domains.FindByID(ctx, withoutMode.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.WAFModeOff, got.WAFMode)

	withMode := &models.Domain{
		AccountID:    accountID,
		Name:         "waf-detect-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		WAFMode:      " Detect ",
	}
	require.NoError(t, domains.Create(ctx, withMode))
	assert.Equal(t, models.WAFModeDetect, withMode.WAFMode)

	got, err = domains.FindByID(ctx, withMode.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.WAFModeDetect, got.WAFMode)
}

func TestListRemovedByNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	otherID, cleanupOther := seedDomainRepoAccount(t, db)
	defer cleanupOther()
	domains := repo.NewDomainRepo(db)
	suffix := "-" + uuid.NewString()[:8] + ".removed.test"
	add := func(account uuid.UUID, name string, removed bool) uuid.UUID {
		d := &models.Domain{AccountID: account, Name: name + suffix, Type: models.DomainTypeAddon,
			Status: models.DomainStatusActive, DocumentRoot: "public_html/" + name}
		require.NoError(t, domains.Create(t.Context(), d))
		if removed {
			require.NoError(t, domains.Delete(t.Context(), d.ID))
		}
		return d.ID
	}
	add(accountID, "twice", true)
	twice := add(accountID, "twice", true)
	add(accountID, "again", true)
	add(accountID, "again", false)
	add(accountID, "live", false)
	add(accountID, "unasked", true)
	add(otherID, "other", true)

	got, err := domains.ListRemovedByNames(t.Context(), accountID,
		[]string{"Twice" + suffix, "again" + suffix, "live" + suffix, "other" + suffix, "never" + suffix})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, twice, got[0].ID, "the one removed last")
	assert.Equal(t, accountID, got[0].AccountID)
}
