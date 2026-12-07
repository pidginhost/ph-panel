package repo_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestResourceRefRepo_Owners(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	ctx := t.Context()

	name := "owners-" + uuid.NewString()[:8] + ".test"
	domain := &models.Domain{
		AccountID: accountID, Name: name, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(ctx, domain))
	live := &models.Subdomain{DomainID: domain.ID, AccountID: accountID, Prefix: "live", DocumentRoot: "public_html/live", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(ctx, live))
	gone := &models.Subdomain{DomainID: domain.ID, AccountID: accountID, Prefix: "gone", DocumentRoot: "public_html/gone", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(ctx, gone))
	require.NoError(t, repo.NewSubdomainRepo(db).Delete(ctx, gone.ID))

	refs := repo.NewResourceRefRepo(db)

	owners, err := refs.Owners(ctx, "subdomain", "LIVE."+name)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{accountID}, owners, "names compare without case")

	owners, err = refs.Owners(ctx, "subdomain", "gone."+name)
	require.NoError(t, err)
	assert.Empty(t, owners, "a soft-deleted row owns nothing")

	owners, err = refs.Owners(ctx, "domain", "live."+name)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{accountID}, owners, "domains and subdomains share vhost paths")

	_, err = db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, accountID)
	require.NoError(t, err)
	owners, err = refs.Owners(ctx, "subdomain", "live."+name)
	require.NoError(t, err)
	assert.Empty(t, owners, "a deleted account owns nothing")
}

func TestResourceRefRepo_ForwarderOwnersPreserveDestinationLocalCase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	domain := &models.Domain{
		AccountID: accountID, Name: "forwarder-" + uuid.NewString() + ".example.com",
		Type: models.DomainTypeAddon, Status: models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	source := "sales@" + domain.Name
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), &models.EmailForwarder{
		AccountID: accountID, DomainID: domain.ID, Source: source, Destination: "Alice@Example.COM",
	}))
	for _, tc := range []struct {
		id    string
		owned bool
	}{
		{source + ":Alice@Example.COM", true},
		{strings.ToUpper(source) + ":Alice@example.com", true},
		{source + ":alice@example.com", false},
		{source + ":other@example.com", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			owners, err := repo.NewResourceRefRepo(db).Owners(t.Context(), "email_forwarder", tc.id)
			require.NoError(t, err)
			if tc.owned {
				require.Equal(t, []uuid.UUID{accountID}, owners)
			} else {
				require.Empty(t, owners, "distinct recipients must remain adoptable and deletable")
			}
		})
	}
}
