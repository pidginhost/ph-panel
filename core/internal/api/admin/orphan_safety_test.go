package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDeleteOrphan_ProtectsSharedAgentNamespaces(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()
	owned := panelOwnedResources(t, db, fix.AccountID)
	databases, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), fix.AccountID)
	require.NoError(t, err)
	require.Len(t, databases, 1)

	for _, tc := range []struct{ kind, id string }{
		{"domain", owned["subdomain"]},
		{"subdomain", owned["domain"]},
		{"database_user", "mariadb:" + databases[0].Username},
		{"database_user", "mysql:" + databases[0].Username},
		{"database_user", strings.Replace(owned["database_user"], "mariadb:", "mysql:", 1)},
	} {
		t.Run(tc.kind+"/"+tc.id, func(t *testing.T) {
			seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, tc.kind, tc.id)
			rec := postOrphanAction(t, router, token, "delete", map[string]string{
				"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
				"resource_type": tc.kind, "resource_id": tc.id,
			})
			assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "resource_owned_by_panel")
			open, err := repo.NewNodeEventRepo(db).HasUnresolvedOrphanDetected(t.Context(), fix.NodeID, fix.AccountID.String(), tc.kind, tc.id)
			require.NoError(t, err)
			assert.True(t, open, "refusal must leave the event actionable")
		})
	}
}

func TestAdoptOrphan_ProtectsOwnedNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	owner := seedOrphanFixture(t, db)
	defer owner.Cleanup()
	stray := seedOrphanFixture(t, db)
	defer stray.Cleanup()
	owned := panelOwnedResources(t, db, owner.AccountID)
	refs := repo.NewResourceRefRepo(db)
	before, err := refs.ListByNode(t.Context(), stray.NodeID)
	require.NoError(t, err)
	for _, tc := range []struct{ kind, id string }{
		{"domain", strings.ToUpper(owned["domain"])},
		{"domain", owned["subdomain"]},
		{"subdomain", owned["domain"]},
		{"database", owned["database"]},
	} {
		t.Run(tc.kind+"/"+tc.id, func(t *testing.T) {
			seedOrphanDetectedEvent(t, db, stray.NodeID, stray.AccountID, tc.kind, tc.id)
			rec := postOrphanAction(t, router, token, "adopt", map[string]string{
				"node_id": stray.NodeID.String(), "tenant_id": stray.AccountID.String(),
				"resource_type": tc.kind, "resource_id": tc.id, "document_root": "/srv/site",
			})
			assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "owned_by_account")
			assert.Contains(t, rec.Body.String(), owner.AccountID.String())
			after, err := refs.ListByNode(t.Context(), stray.NodeID)
			require.NoError(t, err)
			assert.ElementsMatch(t, before, after, "refused adoption must not change any panel resources")
		})
	}
}

func TestDeleteOrphan_RefusesForeignTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()
	otherNode, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()
	name := "foreign-" + uuid.NewString() + ".test"
	seedOrphanDetectedEvent(t, db, otherNode, fix.AccountID, "domain", name)
	rec := postOrphanAction(t, router, ownerToken(t, ownerID), "delete", map[string]string{
		"node_id": otherNode.String(), "tenant_id": fix.AccountID.String(),
		"resource_type": "domain", "resource_id": name,
	})
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "tenant_not_homed_on_node")
}

func TestAdoptOrphan_RefusesDeletedTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()
	_, err := db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, fix.AccountID)
	require.NoError(t, err)
	name := "deleted-" + uuid.NewString() + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", name)
	rec := postOrphanAction(t, router, ownerToken(t, ownerID), "adopt", map[string]string{
		"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
		"resource_type": "domain", "resource_id": name, "document_root": "/srv/site",
	})
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE name = $1`, name).Scan(&count))
	assert.Zero(t, count)
}

func TestDeleteOrphan_AllowsUnknownTenantID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()
	name := "unmanaged-" + uuid.NewString() + ".test"
	seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", name)
	_, err := db.Exec(`UPDATE node_events SET metadata = '{"tenant_id":"unmanaged-tenant"}' WHERE node_id = $1 AND resource_id = $2`, fix.NodeID, name)
	require.NoError(t, err)
	rec := postOrphanAction(t, router, ownerToken(t, ownerID), "delete", map[string]string{
		"node_id": fix.NodeID.String(), "tenant_id": "unmanaged-tenant",
		"resource_type": "domain", "resource_id": name,
	})
	// The fixture agent is unreachable. Reaching the push proves the
	// panel did not block cleanup solely because it never owned the tenant.
	assert.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "agent push failed")
}
