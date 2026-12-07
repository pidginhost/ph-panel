package service_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Moving an account to another node repoints exactly the address records
// that pointed at the old node. Records the tenant aimed elsewhere stay.
func TestDNSHooksNodeChangeRepointsOnlyOldNodeRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	seeded := f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 3600, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "www", TTL: 300, Content: apexTestCDNIP},
		models.DnsRecord{Type: "A", Name: "blog", TTL: 3600, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "shop", TTL: 3600, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "shop", TTL: 3600, Content: apexTestNewNodeIP},
	)
	_, err := f.db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, f.newNodeID, f.accountID)
	require.NoError(t, err)

	acct := f.account(t)
	f.events.Emit(t.Context(), service.Event{
		Type:           service.EventAccountNodeChanged,
		AccountID:      acct.ID,
		Account:        acct,
		NodeID:         &f.newNodeID,
		PreviousNodeID: &f.oldNodeID,
	})

	apex := f.owner(t, "@")
	require.Len(t, apex, 1)
	require.Equal(t, seeded[0].ID, apex[0].ID, "the @ record should be repointed in place")
	require.Equal(t, apexTestNewNodeIP, apex[0].Content)

	www := f.owner(t, "www")
	require.Len(t, www, 1)
	require.Equal(t, apexTestCDNIP, www[0].Content, "a record aimed at a CDN was repointed")

	blog := f.owner(t, "blog")
	require.Len(t, blog, 1)
	require.Equal(t, apexTestNewNodeIP, blog[0].Content)

	shop := f.owner(t, "shop")
	require.Len(t, shop, 1, "repointing must not leave a duplicate of the new address")
	require.Equal(t, apexTestNewNodeIP, shop[0].Content)
}

func TestDNSHooksDelayedNodeChangeUsesCurrentPlacement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	latest, err := f.nodes.FindByID(t.Context(), f.newNodeID)
	require.NoError(t, err)
	latest.Name = "latest-" + uuid.NewString()[:8]
	latest.Hostname = latest.Name + ".example.net"
	latest.IPAddress = "203.0.113.30"
	require.NoError(t, f.nodes.Create(t.Context(), latest))
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM nodes WHERE id=$1`, latest.ID) })
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "www", TTL: 300, Content: apexTestNewNodeIP},
	)
	_, err = f.db.Exec(`UPDATE accounts SET node_id=$1 WHERE id=$2`, latest.ID, f.accountID)
	require.NoError(t, err)
	// Two HTTP updates committed in order, but the first event was delayed
	// until after the second one's DNS pass completed.
	f.events.Emit(t.Context(), service.Event{
		Type: service.EventAccountNodeChanged, AccountID: f.accountID,
		PreviousNodeID: &f.newNodeID, NodeID: &latest.ID,
	})
	f.events.Emit(t.Context(), service.Event{
		Type: service.EventAccountNodeChanged, AccountID: f.accountID,
		PreviousNodeID: &f.oldNodeID, NodeID: &f.newNodeID,
	})
	for _, name := range []string{"@", "www"} {
		got := f.owner(t, name)
		require.Len(t, got, 1)
		require.Equal(t, latest.IPAddress, got[0].Content, "delayed events must converge on the persisted placement")
	}
}

// Placing an unplaced account fills in the default @ and www A records,
// but never next to a record the tenant already published.
func TestDNSHooksNodeAssignedCreatesMissingAddressRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	f.seed(t, models.DnsRecord{Type: "CNAME", Name: "www", TTL: 300, Content: "cdn.example.net."})
	_, err := f.db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, f.newNodeID, f.accountID)
	require.NoError(t, err)

	acct := f.account(t)
	f.events.Emit(t.Context(), service.Event{
		Type:      service.EventAccountNodeChanged,
		AccountID: acct.ID,
		Account:   acct,
		NodeID:    &f.newNodeID,
	})

	apex := f.owner(t, "@")
	require.Len(t, apex, 1)
	require.Equal(t, "A", apex[0].Type)
	require.Equal(t, apexTestNewNodeIP, apex[0].Content)
	www := f.owner(t, "www")
	require.Len(t, www, 1, "an A record was added next to the www CNAME")
	require.Equal(t, "CNAME", www[0].Type)
}
