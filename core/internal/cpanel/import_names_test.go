package cpanel

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// importEventLog records the database events an import emits; the agent
// push hooks listen on the same events.
type importEventLog struct {
	mu    sync.Mutex
	names []string
}

func (l *importEventLog) dispatcher() *service.EventDispatcher {
	d := service.NewEventDispatcher()
	d.On(service.EventDatabaseCreated, func(_ context.Context, e service.Event) {
		l.add(e.Database.Name)
		l.add(e.Database.Username)
	})
	for _, et := range []service.EventType{service.EventDatabaseUserCreated, service.EventDatabaseUserUpdated} {
		d.On(et, func(_ context.Context, e service.Event) { l.add(e.DatabaseUser.Username) })
	}
	return d
}

func (l *importEventLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
}

func (l *importEventLog) has(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, n := range l.names {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

func actionFor(res *ImportResult, kind, name string) (Action, bool) {
	for _, a := range res.Actions {
		if a.Kind == kind && a.Name == name {
			return a, true
		}
	}
	return Action{}, false
}

func importTestUsername() string {
	return "imp" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
}

func accountIDForUsername(t *testing.T, db *sql.DB, username string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, db.QueryRow(
		`SELECT a.id FROM accounts a JOIN users u ON u.id = a.user_id WHERE u.username = $1`, username).Scan(&id))
	return id
}

func TestImporter_RefusesReservedDatabaseIdentifiers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	username := importTestUsername()
	defer cleanupTestUser(t, db, username)

	good := username + "_wp"
	plan := &MigrationPlan{
		Username:   username,
		MainDomain: username + ".example.test",
		Databases: []DatabaseEntry{
			{Name: "mysql", Engine: "mysql"},
			{Name: "postgres", Engine: "postgresql"},
			{Name: "pg_catalog_copy", Engine: "postgresql"},
			{Name: good, Engine: "mysql"},
		},
		DatabaseUsers: []DatabaseUserEntry{
			{Username: "root", Databases: []string{good}},
			{Username: "replicator"},
		},
	}
	events := &importEventLog{}
	res, err := NewImporter(db, events.dispatcher(), service.NewDomainNamePolicy(db, nil)).Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.Error(t, err, "refused resources are reported as errors")
	require.NotNil(t, res.AccountID)

	for _, tc := range []struct{ kind, name string }{
		{"database", "mysql"}, {"database", "postgres"}, {"database", "pg_catalog_copy"},
		{"database_user", "root"}, {"database_user", "replicator"},
	} {
		action, ok := actionFor(res, tc.kind, tc.name)
		require.True(t, ok, "no action recorded for %s %s", tc.kind, tc.name)
		assert.Equal(t, "error", action.Status, "%s %s", tc.kind, tc.name)
		assert.Contains(t, action.Detail, "reserved")
		assert.False(t, events.has(tc.name), "%s %s must not reach the agent", tc.kind, tc.name)
	}
	action, ok := actionFor(res, "database", good)
	require.True(t, ok)
	assert.Equal(t, "create", action.Status)
	assert.True(t, events.has(good))

	assert.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, *res.AccountID))
	assert.Equal(t, 0, countRows(t, db, `SELECT count(*) FROM database_users WHERE account_id=$1`, *res.AccountID))
}

func TestImporter_RefusesDatabaseNamesAnotherAccountHolds(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	defer db.Close() //nolint:errcheck
	ctx := context.Background()

	ownerID, nodeID, cleanup := seedImportOwnerAndNode(t, db)
	defer cleanup()
	victim := importTestUsername()
	defer cleanupTestUser(t, db, victim)
	seedImportAccount(t, ctx, db, ownerID, nodeID, victim, victim+".example.test")
	victimID := accountIDForUsername(t, db, victim)

	// The archive belongs to a cPanel user whose names collide with the
	// victim's: same database, the victim's owner user as a database user,
	// and a database whose generated owner user is the victim's user.
	username := importTestUsername()
	defer cleanupTestUser(t, db, username)
	sharedDB := username + "_shop"
	victimOwner := username + "_owner"
	victimUser := username + "_blog"
	require.NoError(t, repo.NewDatabaseRepo(db).Create(ctx, &models.Database{
		AccountID: victimID, Name: sharedDB, Engine: "mariadb", Username: victimOwner,
	}))
	require.NoError(t, repo.NewDatabaseUserRepo(db).Create(ctx, &models.DatabaseUser{
		AccountID: victimID, Engine: "mysql", Username: victimUser,
	}))

	plan := &MigrationPlan{
		Username:   username,
		MainDomain: username + ".example.test",
		Databases: []DatabaseEntry{
			{Name: sharedDB, Engine: "mysql"},
			{Name: victimUser, Engine: "mysql"},
		},
		DatabaseUsers: []DatabaseUserEntry{{Username: victimOwner}},
	}
	events := &importEventLog{}
	res, err := NewImporter(db, events.dispatcher(), service.NewDomainNamePolicy(db, nil)).Import(ctx, plan, ImportOptions{ResellerID: ownerID, NodeID: &nodeID, Apply: true})
	require.Error(t, err)
	require.NotNil(t, res.AccountID)

	for _, tc := range []struct{ kind, name, detail string }{
		{"database", sharedDB, "database name belongs to another account"},
		{"database", victimUser, "database user name belongs to another account"},
		{"database_user", victimOwner, "database user name belongs to another account"},
	} {
		action, ok := actionFor(res, tc.kind, tc.name)
		require.True(t, ok, "no action recorded for %s %s", tc.kind, tc.name)
		assert.Equal(t, "error", action.Status)
		assert.Contains(t, action.Detail, tc.detail)
		assert.False(t, events.has(tc.name), "%s %s must not reach the agent", tc.kind, tc.name)
	}
	assert.Equal(t, 0, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, *res.AccountID))
	assert.Equal(t, 0, countRows(t, db, `SELECT count(*) FROM database_users WHERE account_id=$1`, *res.AccountID))
	assert.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1 AND name=$2`, victimID, sharedDB),
		"the victim keeps its database")
}

func TestImporter_DryRunFlagsReservedNames(t *testing.T) {
	plan := &MigrationPlan{
		Databases:     []DatabaseEntry{{Name: "mysql", Engine: "mysql"}, {Name: "jdoe_wp", Engine: "mysql"}},
		DatabaseUsers: []DatabaseUserEntry{{Username: "root", Databases: []string{"jdoe_wp"}}},
	}
	res := &ImportResult{Summary: map[string]int{}}
	(&Importer{}).planResources(plan, res)

	action, ok := actionFor(res, "database", "mysql")
	require.True(t, ok)
	assert.Equal(t, "error", action.Status)
	assert.Contains(t, action.Detail, "reserved")
	action, ok = actionFor(res, "database_user", "root")
	require.True(t, ok)
	assert.Equal(t, "error", action.Status)
	_, granted := actionFor(res, "grant", "root")
	assert.False(t, granted, "a refused user gets no grant")
	action, ok = actionFor(res, "database", "jdoe_wp")
	require.True(t, ok)
	assert.Equal(t, "create", action.Status)
}
