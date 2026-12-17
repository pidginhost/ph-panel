package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func (f *staticFixture) parked(t *testing.T, target *models.Domain) *models.Domain {
	t.Helper()
	d := &models.Domain{
		AccountID:           f.accountID,
		Name:                "parked-" + uuid.NewString()[:8] + ".test",
		Type:                models.DomainTypeParked,
		DocumentRoot:        target.DocumentRoot,
		Status:              models.DomainStatusActive,
		AliasTargetDomainID: &target.ID,
	}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d
}

func TestDomainCreateRecordsTheParkedTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	target := f.domain(t, models.DomainTypeAddon, "sites/target")
	parked := f.parked(t, target)
	domains := repo.NewDomainRepo(f.db)

	stored, err := domains.FindByID(t.Context(), parked.ID)
	require.NoError(t, err)
	require.Equal(t, target.ID, *stored.AliasTargetDomainID)
	listed, err := domains.ListByAccount(t.Context(), f.accountID)
	require.NoError(t, err)
	for _, d := range listed {
		if d.ID == parked.ID {
			require.Equal(t, target.ID, *d.AliasTargetDomainID)
		}
	}

	other := newStaticFixture(t, models.StatusActive)
	foreign := other.domain(t, models.DomainTypeAddon, "public_html")
	removed := f.domain(t, models.DomainTypeAddon, "sites/removed")
	require.NoError(t, domains.Delete(t.Context(), removed.ID))
	for name, bad := range map[string]uuid.UUID{
		"another account's domain": foreign.ID,
		"a parked domain":          parked.ID,
		"a removed domain":         removed.ID,
		"an unknown domain":        uuid.New(),
	} {
		d := &models.Domain{
			AccountID:           f.accountID,
			Name:                "refused-" + uuid.NewString()[:8] + ".test",
			Type:                models.DomainTypeParked,
			DocumentRoot:        "public_html",
			Status:              models.DomainStatusActive,
			AliasTargetDomainID: &bad,
		}
		require.ErrorIs(t, domains.Create(t.Context(), d), repo.ErrAliasTargetInvalid, name)
	}
}

func TestDomainListParkedOn(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	target := f.domain(t, models.DomainTypeAddon, "sites/target")
	elsewhere := f.domain(t, models.DomainTypeAddon, "sites/elsewhere")
	first := f.parked(t, target)
	second := f.parked(t, target)
	removed := f.parked(t, target)
	f.parked(t, elsewhere)
	domains := repo.NewDomainRepo(f.db)
	require.NoError(t, domains.Delete(t.Context(), removed.ID))

	parked, err := domains.ListParkedOn(t.Context(), target.ID)
	require.NoError(t, err)
	var ids []uuid.UUID
	for _, d := range parked {
		ids = append(ids, d.ID)
		require.Equal(t, target.ID, *d.AliasTargetDomainID)
	}
	require.ElementsMatch(t, []uuid.UUID{first.ID, second.ID}, ids)
}

// Pointing a parked domain at a site sets its folder with it; a plain
// folder clears the target, because the parked domain no longer follows
// any site.
func TestDomainSetAliasTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	first := f.domain(t, models.DomainTypeAddon, "sites/first")
	second := f.domain(t, models.DomainTypeAddon, "sites/second")
	parked := f.parked(t, first)
	domains := repo.NewDomainRepo(f.db)
	ctx := t.Context()

	require.NoError(t, domains.SetAliasTarget(ctx, parked.ID, &second.ID, "sites/second"))
	stored, err := domains.FindByID(ctx, parked.ID)
	require.NoError(t, err)
	require.Equal(t, second.ID, *stored.AliasTargetDomainID)
	require.Equal(t, "sites/second", stored.DocumentRoot)

	require.NoError(t, domains.SetAliasTarget(ctx, parked.ID, nil, "sites/own"))
	stored, err = domains.FindByID(ctx, parked.ID)
	require.NoError(t, err)
	require.Nil(t, stored.AliasTargetDomainID)
	require.Equal(t, "sites/own", stored.DocumentRoot)

	other := newStaticFixture(t, models.StatusActive)
	foreign := other.domain(t, models.DomainTypeAddon, "public_html")
	sibling := f.parked(t, first)
	for name, bad := range map[string]uuid.UUID{
		"another account's domain": foreign.ID,
		"a parked domain":          sibling.ID,
		"itself":                   parked.ID,
		"an unknown domain":        uuid.New(),
	} {
		require.ErrorIs(t, domains.SetAliasTarget(ctx, parked.ID, &bad, "x"), repo.ErrAliasTargetInvalid, name)
	}
	require.ErrorIs(t, domains.SetAliasTarget(ctx, first.ID, &second.ID, "x"), repo.ErrAliasTargetInvalid,
		"only a parked domain has a target")
	stored, err = domains.FindByID(ctx, parked.ID)
	require.NoError(t, err)
	require.Nil(t, stored.AliasTargetDomainID, "a refused target changes nothing")
	require.Equal(t, "sites/own", stored.DocumentRoot)

	require.NoError(t, domains.Delete(ctx, parked.ID))
	require.ErrorIs(t, domains.SetAliasTarget(ctx, parked.ID, &first.ID, "sites/first"), sql.ErrNoRows)
}

// Removing a domain leaves the parked domains that showed it with their
// folder and no target.
func TestDomainDeleteUnlinksParkedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	target := f.domain(t, models.DomainTypeAddon, "sites/target")
	parked := f.parked(t, target)
	domains := repo.NewDomainRepo(f.db)

	require.NoError(t, domains.Delete(t.Context(), target.ID))
	stored, err := domains.FindByID(t.Context(), parked.ID)
	require.NoError(t, err)
	require.Nil(t, stored.AliasTargetDomainID)
	require.Equal(t, "sites/target", stored.DocumentRoot)
	require.Equal(t, models.DomainStatusActive, stored.Status)
}
