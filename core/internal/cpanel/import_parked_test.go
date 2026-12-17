package cpanel

import (
	"bytes"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Imported parked domains follow the site that serves their folder when
// exactly one does, as the panel's existing parked domains were linked,
// whether the archive lists them before or after that site.
func TestImporter_LinksParkedDomainsToTheirSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	cleanupJdoe(t, db)
	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)

	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	require.NoError(t, err)
	suffix := uuid.NewString()[:8]
	name := func(label string) string { return label + "-" + suffix + ".test" }
	plan.Domains = append(plan.Domains,
		DomainEntry{Name: name("early"), Type: DomainParked, DocumentRoot: "shop"},
		DomainEntry{Name: name("shop"), Type: DomainAddon, DocumentRoot: "shop/"},
		DomainEntry{Name: name("main-alias"), Type: DomainParked, DocumentRoot: "public_html"},
		DomainEntry{Name: name("dup-1"), Type: DomainAddon, DocumentRoot: "dup"},
		DomainEntry{Name: name("dup-alias"), Type: DomainParked, DocumentRoot: "dup"},
		DomainEntry{Name: name("dup-2"), Type: DomainAddon, DocumentRoot: "/home/jdoe/dup"},
		DomainEntry{Name: name("lonely"), Type: DomainParked, DocumentRoot: "nowhere"},
	)

	res, err := NewImporter(db, service.NewEventDispatcher(), service.NewDomainNamePolicy(db, nil)).Import(t.Context(), plan,
		ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.NoError(t, err)
	require.NotNil(t, res.AccountID)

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
	require.Equal(t, name("shop"), targetOf("early"), "listed before its site")
	require.Equal(t, "example.com", targetOf("main-alias"))
	require.Empty(t, targetOf("dup-alias"), "two sites serve the folder")
	require.Empty(t, targetOf("lonely"))
}
