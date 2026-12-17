package repo_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func (f *staticFixture) setHome(t *testing.T, home string) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET home_dir=$2 WHERE id=$1`, f.accountID, home)
	require.NoError(t, err)
}

func (f *staticFixture) targetOf(t *testing.T, id uuid.UUID) *uuid.UUID {
	t.Helper()
	d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d.AliasTargetDomainID
}

// Parked domains created by an import or an adoption are linked by the rule
// the migration used, whatever order their domains were created in.
func TestDomainLinkParkedByFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	f.setHome(t, "/home/linker")
	domains := repo.NewDomainRepo(f.db)

	// Created before the site it shows.
	early := f.domain(t, models.DomainTypeParked, "/home/linker/sites/shop/")
	shared := f.domain(t, models.DomainTypeParked, "shared")
	nowhere := f.domain(t, models.DomainTypeParked, "nowhere")
	shop := f.domain(t, models.DomainTypeAddon, "sites/shop")
	f.domain(t, models.DomainTypeAddon, "shared")
	f.domain(t, models.DomainTypeAddon, "/home/linker/shared")
	main := f.domain(t, models.DomainTypeAddon, "/home/linker/public_html")
	late := f.domain(t, models.DomainTypeParked, "public_html")
	// A parked domain whose target was chosen stays with it.
	other := f.domain(t, models.DomainTypeAddon, "sites/other")
	chosen := f.parked(t, other)
	require.NoError(t, domains.SetAliasTarget(t.Context(), chosen.ID, &other.ID, "public_html"))
	removed := f.domain(t, models.DomainTypeParked, "public_html")
	require.NoError(t, domains.Delete(t.Context(), removed.ID))

	linked, err := domains.LinkParkedByFolder(t.Context(), f.accountID)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{early.ID, late.ID}, linked)
	require.Equal(t, &shop.ID, f.targetOf(t, early.ID))
	require.Equal(t, &main.ID, f.targetOf(t, late.ID))
	require.Nil(t, f.targetOf(t, shared.ID), "two sites serve the folder")
	require.Nil(t, f.targetOf(t, nowhere.ID))
	require.Equal(t, &other.ID, f.targetOf(t, chosen.ID))
	require.Nil(t, f.targetOf(t, removed.ID))

	linked, err = domains.LinkParkedByFolder(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Empty(t, linked, "a second pass changes nothing")
}

// A site moved to another folder by hand leaves its parked domains on the
// old one; they stop following it. A folder spelled differently is the same
// folder and unlinks nothing.
func TestDomainSetDocumentRootUnlinksParkedDomainsLeftBehind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	f.setHome(t, "/home/mover")
	domains := repo.NewDomainRepo(f.db)
	site := f.domain(t, models.DomainTypeAddon, "sites/site")
	parked := f.parked(t, site)
	// Linked by choice while serving a folder of its own.
	chosen := f.parked(t, site)
	require.NoError(t, domains.SetAliasTarget(t.Context(), chosen.ID, &site.ID, "sites/chosen"))
	bystander := f.domain(t, models.DomainTypeAddon, "sites/bystander")
	follower := f.parked(t, bystander)

	require.NoError(t, domains.SetDocumentRoot(t.Context(), site.ID, "/home/mover/sites/site/"))
	require.Equal(t, &site.ID, f.targetOf(t, parked.ID), "the same folder unlinks nothing")
	require.Equal(t, &site.ID, f.targetOf(t, chosen.ID), "the same folder unlinks nothing")

	require.NoError(t, domains.SetDocumentRoot(t.Context(), site.ID, "sites/moved"))
	require.Nil(t, f.targetOf(t, parked.ID))
	require.Nil(t, f.targetOf(t, chosen.ID))
	stored, err := domains.FindByID(t.Context(), parked.ID)
	require.NoError(t, err)
	require.Equal(t, "sites/site", stored.DocumentRoot, "the parked domain keeps its folder")
	require.Equal(t, &bystander.ID, f.targetOf(t, follower.ID))
}

// Moving a site and its parked domains together, in one transaction and
// parked domains first, keeps them linked.
func TestDomainMoveSiteWithItsParkedDomainsKeepsThemLinked(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	f.setHome(t, "/home/switcher")
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	parked := f.parked(t, site)

	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	inTx := repo.NewDomainRepo(tx)
	followers, err := inTx.ListParkedOn(t.Context(), site.ID)
	require.NoError(t, err)
	require.Len(t, followers, 1)
	const root = "sites/switcher/current"
	for _, p := range followers {
		require.NoError(t, inTx.SetAliasTarget(t.Context(), p.ID, &site.ID, root))
	}
	require.NoError(t, inTx.SetDocumentRoot(t.Context(), site.ID, root))
	require.NoError(t, tx.Commit())

	stored, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), parked.ID)
	require.NoError(t, err)
	require.Equal(t, root, stored.DocumentRoot)
	require.Equal(t, &site.ID, stored.AliasTargetDomainID)
}
