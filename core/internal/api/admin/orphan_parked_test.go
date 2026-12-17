package admin_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// An adopted parked domain follows the site that serves its folder when
// exactly one does, whether it is adopted before or after that site.
func TestAdoptOrphanLinksParkedDomainsToTheirSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	fix := seedOrphanFixture(t, db)
	t.Cleanup(fix.Cleanup)
	home := "/home/" + fix.Username
	_, err := db.Exec(`UPDATE accounts SET home_dir=$2 WHERE id=$1`, fix.AccountID, home)
	require.NoError(t, err)

	suffix := uuid.NewString()[:8]
	name := func(label string) string { return label + "-" + suffix + ".test" }
	adopt := func(label, domainType, root string) {
		t.Helper()
		seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", name(label))
		rec := postOrphanAction(t, router, ownerToken(t, ownerID), "adopt", map[string]string{
			"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
			"resource_type": "domain", "resource_id": name(label), "domain_type": domainType, "document_root": root,
		})
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}
	domains := repo.NewDomainRepo(db)
	targetOf := func(label string) string {
		t.Helper()
		d, err := domains.FindActiveByName(t.Context(), name(label))
		require.NoError(t, err)
		require.NotNil(t, d, label)
		if d.AliasTargetDomainID == nil {
			return ""
		}
		target, err := domains.FindByID(t.Context(), *d.AliasTargetDomainID)
		require.NoError(t, err)
		return target.Name
	}

	adopt("early", "parked", home+"/shop")
	require.Empty(t, targetOf("early"), "its site is not adopted yet")
	adopt("shop", "addon", home+"/shop/")
	require.Equal(t, name("shop"), targetOf("early"), "adopting the site links the parked domain")
	adopt("late", "parked", home+"/shop")
	require.Equal(t, name("shop"), targetOf("late"))

	adopt("dup-1", "addon", home+"/dup")
	adopt("dup-2", "addon", home+"/dup")
	adopt("dup-alias", "parked", home+"/dup")
	require.Empty(t, targetOf("dup-alias"), "two sites serve the folder")
}
