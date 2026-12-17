package repo_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedDatabaseTestAccount creates the minimum row set that the
// databases FK to accounts (and accounts' FK to users) require. The
// returned cleanup removes everything in reverse order so the test
// leaves the schema empty for the next run.
func seedDatabaseTestAccount(t *testing.T, db *sql.DB) (uuid.UUID, func()) {
	t.Helper()
	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@db.test")
	if err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@db.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "db-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	return accountID, func() {
		_, _ = db.Exec("DELETE FROM databases WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}
}

func TestDatabaseRepo_CreateAndFind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	r := repo.NewDatabaseRepo(db)
	name, username := claimName("app_db"), claimName("app_user")
	d := &models.Database{
		AccountID: accountID,
		Name:      name,
		Engine:    "mariadb",
		Username:  username,
	}
	if err := r.Create(t.Context(), d); err != nil {
		t.Fatalf("create: %v", err)
	}
	if d.ID == uuid.Nil {
		t.Fatal("Create did not populate ID")
	}
	if d.CreatedAt.IsZero() {
		t.Error("Create did not populate CreatedAt")
	}

	got, err := r.FindByID(t.Context(), d.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil {
		t.Fatal("expected row, got nil")
	}
	if got.Name != name || got.Engine != "mariadb" || got.Username != username {
		t.Errorf("row fields mismatch: %+v", got)
	}
	if got.AccountID != accountID {
		t.Errorf("account_id: got %s, want %s", got.AccountID, accountID)
	}
}

func TestDatabaseRepo_CreateRejectsFullMatchingCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	clusters := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-db-cap-" + uuid.NewString()[:8])
	cluster.MaxDatabases = 1
	if err := clusters.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()
	cleanupNode := addTestClusterMember(t, db, clusters, cluster, "pg-db-cap-"+uuid.NewString()[:8])
	defer cleanupNode()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID); err != nil {
		t.Fatalf("place account: %v", err)
	}

	databases := repo.NewDatabaseRepo(db)
	if err := databases.Create(t.Context(), &models.Database{
		AccountID: accountID,
		Name:      "first_" + uuid.NewString()[:8],
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  claimName("u"),
	}); err != nil {
		t.Fatalf("create first database: %v", err)
	}

	err := databases.Create(t.Context(), &models.Database{
		AccountID: accountID,
		Name:      "second_" + uuid.NewString()[:8],
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  claimName("u"),
	})
	if !errors.Is(err, repo.ErrDbClusterCapacity) {
		t.Fatalf("expected ErrDbClusterCapacity, got %v", err)
	}
}

func TestDatabaseRepo_CreateRejectsMemberlessMatchingCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	clusters := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-db-memberless-" + uuid.NewString()[:8])
	if err := clusters.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID); err != nil {
		t.Fatalf("place account: %v", err)
	}

	err := repo.NewDatabaseRepo(db).Create(t.Context(), &models.Database{
		AccountID: accountID,
		Name:      "blocked_" + uuid.NewString()[:8],
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  claimName("u"),
	})
	if !errors.Is(err, repo.ErrDbClusterUnavailable) {
		t.Fatalf("expected ErrDbClusterUnavailable, got %v", err)
	}
}

func TestDatabaseRepo_CreateDoesNotChargeDifferentEngineAgainstClusterCapacity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	clusters := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-db-different-engine-" + uuid.NewString()[:8])
	cluster.MaxDatabases = 1
	if err := clusters.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()
	cleanupNode := addTestClusterMember(t, db, clusters, cluster, "pg-db-engine-"+uuid.NewString()[:8])
	defer cleanupNode()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID); err != nil {
		t.Fatalf("place account: %v", err)
	}

	err := repo.NewDatabaseRepo(db).Create(t.Context(), &models.Database{
		AccountID: accountID,
		Name:      "mysql_" + uuid.NewString()[:8],
		Engine:    models.DbClusterEngineMariaDB,
		Username:  claimName("u"),
	})
	if err != nil {
		t.Fatalf("different-engine database should stay node-local: %v", err)
	}

	err = repo.NewDatabaseRepo(db).Create(t.Context(), &models.Database{
		AccountID: accountID,
		Name:      "pg_" + uuid.NewString()[:8],
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  claimName("u"),
	})
	if err != nil {
		t.Fatalf("different-engine database must not consume PostgreSQL cluster capacity: %v", err)
	}
}

func TestDatabaseRepo_FindByIDUnknownReturnsNilNil(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDatabaseRepo(db)
	got, err := r.FindByID(t.Context(), uuid.New())
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got != nil {
		t.Errorf("unknown id must return nil, got %+v", got)
	}
}

func TestDatabaseRepo_UniqueNamePerAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// The UNIQUE(account_id, name) constraint mirrors the agent's
	// identity key so the panel rejects duplicates at the DB layer
	// before a CreateDatabase handler reaches the dispatch hook.
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	r := repo.NewDatabaseRepo(db)
	dup := claimName("dup")
	first := &models.Database{AccountID: accountID, Name: dup, Engine: "mariadb"}
	if err := r.Create(t.Context(), first); err != nil {
		t.Fatalf("first create: %v", err)
	}

	second := &models.Database{AccountID: accountID, Name: dup, Engine: "mariadb"}
	if err := r.Create(t.Context(), second); err == nil {
		t.Fatal("expected unique-violation error on duplicate (account_id, name)")
	}
}

func TestDatabaseRepo_ListByAccountSortedByName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	r := repo.NewDatabaseRepo(db)
	// One random stem keeps the three names unique across runs without
	// changing their relative order.
	stem := claimName("sorted")
	alpha, mike, zeta := stem+"_alpha_db", stem+"_mike_db", stem+"_zeta_db"
	for _, n := range []string{zeta, alpha, mike} {
		if err := r.Create(t.Context(), &models.Database{
			AccountID: accountID, Name: n, Engine: "postgresql",
		}); err != nil {
			t.Fatalf("seed %q: %v", n, err)
		}
	}

	list, err := r.ListByAccount(t.Context(), accountID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(list))
	}
	if list[0].Name != alpha || list[1].Name != mike || list[2].Name != zeta {
		t.Errorf("unsorted result: %+v", list)
	}
}

func TestDatabaseRepo_ListByAccountEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	r := repo.NewDatabaseRepo(db)
	list, err := r.ListByAccount(t.Context(), accountID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("expected empty list, got %+v", list)
	}
}

func TestDatabaseRepo_DeleteIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Delete of a missing row must be a no-op, matching the agent's
	// DELETE ApplyChange semantics against a missing resource.
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	r := repo.NewDatabaseRepo(db)
	d := &models.Database{AccountID: accountID, Name: claimName("to_delete"), Engine: "mariadb"}
	if err := r.Create(t.Context(), d); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := r.Delete(t.Context(), d.ID); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	// Second delete on the same id is a no-op.
	if err := r.Delete(t.Context(), d.ID); err != nil {
		t.Errorf("second delete must be no-op, got %v", err)
	}

	got, err := r.FindByID(t.Context(), d.ID)
	if err != nil {
		t.Fatalf("find after delete: %v", err)
	}
	if got != nil {
		t.Errorf("expected row gone, got %+v", got)
	}
}

func TestDatabaseRepo_CascadeOnAccountDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// ON DELETE CASCADE on the account FK ensures database rows
	// disappear when their account is removed — no dangling rows.
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)

	r := repo.NewDatabaseRepo(db)
	d := &models.Database{AccountID: accountID, Name: claimName("cascaded"), Engine: "mariadb"}
	if err := r.Create(t.Context(), d); err != nil {
		t.Fatalf("create: %v", err)
	}
	dbID := d.ID

	cleanup() // drops accounts row; cascade drops databases row

	got, err := r.FindByID(t.Context(), dbID)
	if err != nil {
		t.Fatalf("find after cascade: %v", err)
	}
	if got != nil {
		t.Errorf("cascade did not drop database row: %+v", got)
	}
}

func TestDatabaseRepo_CreateRejectsIncompletePayload(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Front-door validation rejects missing required fields before a
	// DB round-trip. No DB needed for this one.
	r := repo.NewDatabaseRepo(nil)

	if err := r.Create(t.Context(), nil); err == nil {
		t.Error("nil Database must error")
	}
	if err := r.Create(t.Context(), &models.Database{Name: "x", Engine: "y"}); err == nil {
		t.Error("missing AccountID must error")
	}
	if err := r.Create(t.Context(), &models.Database{AccountID: uuid.New(), Engine: "y"}); err == nil {
		t.Error("missing Name must error")
	}
	if err := r.Create(t.Context(), &models.Database{AccountID: uuid.New(), Name: "x"}); err == nil {
		t.Error("missing Engine must error")
	}
}

// The folder of a WordPress install is stored as given and read back by
// every finder; a database without one reads back as nil.
func TestDatabaseRepo_WordPressFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()
	r := repo.NewDatabaseRepo(db)

	folder := ""
	wp := &models.Database{AccountID: accountID, DomainID: &domainID, DocumentRoot: &folder, Name: claimName("wp_a"), Engine: "mariadb"}
	plain := &models.Database{AccountID: accountID, Name: claimName("plain"), Engine: "mariadb"}
	require.NoError(t, r.Create(t.Context(), wp))
	require.NoError(t, r.Create(t.Context(), plain))

	byID, err := r.FindByID(t.Context(), wp.ID)
	require.NoError(t, err)
	byDomain, err := r.ListByDomain(t.Context(), domainID)
	require.NoError(t, err)
	require.Len(t, byDomain, 1)
	byAccount, err := r.ListByAccount(t.Context(), accountID)
	require.NoError(t, err)
	require.Len(t, byAccount, 2)
	for _, got := range append(byAccount, *byID, byDomain[0]) {
		require.Nil(t, got.FilesState)
		if got.ID == plain.ID {
			require.Nil(t, got.DocumentRoot)
			continue
		}
		require.NotNil(t, got.DocumentRoot, "an empty folder is a known one")
		require.Equal(t, folder, *got.DocumentRoot)
	}

	require.NoError(t, r.SetFilesState(t.Context(), wp.ID, models.DatabaseFilesWritten))
	require.NoError(t, r.SetFilesState(t.Context(), wp.ID, models.DatabaseFilesRemoved))
	byID, err = r.FindByID(t.Context(), wp.ID)
	require.NoError(t, err)
	require.NotNil(t, byID.FilesState)
	require.Equal(t, models.DatabaseFilesRemoved, *byID.FilesState)
	require.Error(t, r.SetFilesState(t.Context(), wp.ID, "other"), "only known states")
}

func TestDatabaseUserRepo_CreateListAndGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	databases := repo.NewDatabaseRepo(db)
	appDBName, readerName := claimName("app_db"), claimName("app_reader")
	appDB := &models.Database{AccountID: accountID, Name: appDBName, Engine: "mariadb", Username: claimName("owner")}
	if err := databases.Create(t.Context(), appDB); err != nil {
		t.Fatalf("create database: %v", err)
	}

	users := repo.NewDatabaseUserRepo(db)
	user := &models.DatabaseUser{AccountID: accountID, Engine: "mariadb", Username: readerName}
	if err := users.Create(t.Context(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if user.ID == uuid.Nil {
		t.Fatal("Create did not populate user ID")
	}

	if err := users.SetGrants(t.Context(), user.ID, []models.DatabaseGrant{{
		DatabaseID: appDB.ID,
		Privileges: []string{"SELECT", "UPDATE"},
	}}); err != nil {
		t.Fatalf("set grants: %v", err)
	}

	got, err := users.FindByID(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("find user: %v", err)
	}
	if got == nil {
		t.Fatal("expected database user row")
	}
	if got.Username != readerName || got.Engine != "mariadb" {
		t.Fatalf("user fields mismatch: %+v", got)
	}
	if len(got.Grants) != 1 {
		t.Fatalf("expected one grant, got %+v", got.Grants)
	}
	if got.Grants[0].DatabaseID != appDB.ID || got.Grants[0].DatabaseName != appDBName {
		t.Fatalf("grant database mismatch: %+v", got.Grants[0])
	}
	if len(got.Grants[0].Privileges) != 2 || got.Grants[0].Privileges[0] != "SELECT" || got.Grants[0].Privileges[1] != "UPDATE" {
		t.Fatalf("grant privileges mismatch: %+v", got.Grants[0].Privileges)
	}

	list, err := users.ListByAccount(t.Context(), accountID)
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(list) != 1 || len(list[0].Grants) != 1 {
		t.Fatalf("expected listed user with grant, got %+v", list)
	}
}

func TestDatabaseUserRepo_DeleteCascadesGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	databases := repo.NewDatabaseRepo(db)
	appDB := &models.Database{AccountID: accountID, Name: claimName("drop_db"), Engine: "postgresql", Username: claimName("owner")}
	if err := databases.Create(t.Context(), appDB); err != nil {
		t.Fatalf("create database: %v", err)
	}

	users := repo.NewDatabaseUserRepo(db)
	user := &models.DatabaseUser{AccountID: accountID, Engine: "postgresql", Username: claimName("to_drop")}
	if err := users.Create(t.Context(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := users.SetGrants(t.Context(), user.ID, []models.DatabaseGrant{{
		DatabaseID: appDB.ID,
		Privileges: []string{"ALL"},
	}}); err != nil {
		t.Fatalf("set grants: %v", err)
	}

	if err := users.Delete(t.Context(), user.ID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	grants, err := users.ListGrants(t.Context(), user.ID)
	if err != nil {
		t.Fatalf("list grants after delete: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected user grants to cascade, got %+v", grants)
	}
}
