package repo_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// A new domain starts unverified with its own token, unless a trusted
// creator names how it was verified or the account already verified a
// parent of it. A verification is recorded once.
func TestDomainRepoOwnershipVerification(t *testing.T) {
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
	ctx := t.Context()
	create := func(account uuid.UUID, name, via string) *models.Domain {
		t.Helper()
		d := &models.Domain{AccountID: account, Name: name, Type: models.DomainTypeAddon,
			DocumentRoot: "public_html", Status: models.DomainStatusActive, OwnershipVerifiedVia: via}
		require.NoError(t, domains.Create(ctx, d))
		return d
	}
	label := uuid.NewString()[:8]

	parent := create(accountID, "own-"+label+".test", "")
	require.Nil(t, parent.OwnershipVerifiedAt)
	require.Empty(t, parent.OwnershipVerifiedVia)
	require.Regexp(t, `^[0-9a-f]{32}$`, parent.OwnershipToken)
	loaded, err := domains.FindByID(ctx, parent.ID)
	require.NoError(t, err)
	require.Nil(t, loaded.OwnershipVerifiedAt)
	require.Equal(t, parent.OwnershipToken, loaded.OwnershipToken)

	// A child of an unverified domain is not verified by it.
	early := create(accountID, "early.own-"+label+".test", "")
	require.Nil(t, early.OwnershipVerifiedAt)

	marked, err := domains.MarkOwnershipVerified(ctx, parent.ID, models.OwnershipViaTXT)
	require.NoError(t, err)
	require.True(t, marked)
	marked, err = domains.MarkOwnershipVerified(ctx, parent.ID, models.OwnershipViaDelegation)
	require.NoError(t, err)
	require.False(t, marked, "a verification is recorded once")
	loaded, err = domains.FindByID(ctx, parent.ID)
	require.NoError(t, err)
	require.NotNil(t, loaded.OwnershipVerifiedAt)
	require.Equal(t, models.OwnershipViaTXT, loaded.OwnershipVerifiedVia)
	verified, err := domains.OwnershipVerified(ctx, parent.ID)
	require.NoError(t, err)
	require.True(t, verified)

	child := create(accountID, "shop.own-"+label+".test", "")
	require.NotNil(t, child.OwnershipVerifiedAt)
	require.Equal(t, models.OwnershipViaParent, child.OwnershipVerifiedVia)
	// A legacy domain was never proven, and may be a name the operator
	// reserves, so its children verify on their own.
	create(accountID, "Legacy-"+label+".test.", models.OwnershipViaLegacy)
	legacyChild := create(accountID, "shop.legacy-"+label+".test", "")
	require.Nil(t, legacyChild.OwnershipVerifiedAt)
	// Parent spellings use the same canonical lookup as admission.
	create(accountID, "Spelled-"+label+".test.", models.OwnershipViaOwner)
	spelledChild := create(accountID, "shop.spelled-"+label+".test", "")
	require.Equal(t, models.OwnershipViaParent, spelledChild.OwnershipVerifiedVia)
	// A name that only ends in the parent's labels is not under it.
	lookalike := create(accountID, "xown-"+label+".test", "")
	require.Nil(t, lookalike.OwnershipVerifiedAt)

	imported := create(otherID, "import-"+label+".test", models.OwnershipViaImport)
	require.NotNil(t, imported.OwnershipVerifiedAt)
	require.Equal(t, models.OwnershipViaImport, imported.OwnershipVerifiedVia)

	unverified, err := domains.ListOwnershipUnverified(ctx, true, uuid.Nil, 10000)
	require.NoError(t, err)
	require.Contains(t, unverified, early.ID)
	require.Contains(t, unverified, lookalike.ID)
	require.NotContains(t, unverified, parent.ID)
	require.NotContains(t, unverified, imported.ID)
	_, err = db.Exec(`UPDATE domains SET created_at = NOW() - INTERVAL '31 days' WHERE id = $1`, early.ID)
	require.NoError(t, err)
	recent, err := domains.ListOwnershipUnverified(ctx, false, uuid.Nil, 10000)
	require.NoError(t, err)
	require.NotContains(t, recent, early.ID, "older domains wait for the hourly pass")
	require.Contains(t, recent, lookalike.ID)

	missing, err := domains.OwnershipVerified(ctx, uuid.New())
	require.NoError(t, err)
	require.False(t, missing)
}
