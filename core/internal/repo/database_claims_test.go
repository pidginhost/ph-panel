package repo_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// claimName returns a name no other test run has claimed. Database and user
// names are unique across every account, so fixed fixture names would
// collide with rows an earlier run left behind.
func claimName(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
}

func TestDatabaseRepo_NameIsClaimedAcrossAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	owner, cleanupOwner := seedDatabaseTestAccount(t, db)
	defer cleanupOwner()
	other, cleanupOther := seedDatabaseTestAccount(t, db)
	defer cleanupOther()

	databases := repo.NewDatabaseRepo(db)
	name := claimName("victim_db")
	require.NoError(t, databases.Create(t.Context(), &models.Database{
		AccountID: owner, Name: name, Engine: "mariadb", Username: claimName("victim_u"),
	}))

	for _, candidate := range []string{name, strings.ToUpper(name)} {
		err := databases.Create(t.Context(), &models.Database{
			AccountID: other, Name: candidate, Engine: "mariadb", Username: claimName("attacker_u"),
		})
		assert.ErrorIs(t, err, repo.ErrDatabaseNameTaken, "another account must not get %q", candidate)
	}

	// A different engine is still the same claim: the panel does not know
	// which server the other account's rows land on after a migration.
	err := databases.Create(t.Context(), &models.Database{
		AccountID: other, Name: name, Engine: "postgresql", Username: claimName("attacker_u"),
	})
	assert.ErrorIs(t, err, repo.ErrDatabaseNameTaken)

	rows, err := databases.ListByAccount(t.Context(), other)
	require.NoError(t, err)
	assert.Empty(t, rows, "a refused create must not leave a row behind")
}

func TestDatabaseRepo_UserNameIsClaimedAcrossAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	owner, cleanupOwner := seedDatabaseTestAccount(t, db)
	defer cleanupOwner()
	other, cleanupOther := seedDatabaseTestAccount(t, db)
	defer cleanupOther()

	databases := repo.NewDatabaseRepo(db)
	users := repo.NewDatabaseUserRepo(db)
	ownerUser := claimName("victim_owner")
	standaloneUser := claimName("victim_reader")
	require.NoError(t, databases.Create(t.Context(), &models.Database{
		AccountID: owner, Name: claimName("victim_db"), Engine: "mariadb", Username: ownerUser,
	}))
	require.NoError(t, users.Create(t.Context(), &models.DatabaseUser{
		AccountID: owner, Engine: "mariadb", Username: standaloneUser,
	}))

	for _, taken := range []string{ownerUser, standaloneUser, strings.ToUpper(ownerUser)} {
		err := databases.Create(t.Context(), &models.Database{
			AccountID: other, Name: claimName("attacker_db"), Engine: "mariadb", Username: taken,
		})
		assert.ErrorIs(t, err, repo.ErrDatabaseUserTaken, "database owner %q belongs to another account", taken)

		err = users.Create(t.Context(), &models.DatabaseUser{AccountID: other, Engine: "mariadb", Username: taken})
		assert.ErrorIs(t, err, repo.ErrDatabaseUserTaken, "database user %q belongs to another account", taken)
	}

	dbRows, err := databases.ListByAccount(t.Context(), other)
	require.NoError(t, err)
	assert.Empty(t, dbRows)
	userRows, err := users.ListByAccount(t.Context(), other)
	require.NoError(t, err)
	assert.Empty(t, userRows)
}

func TestDatabaseRepo_AccountReusesItsOwnUserName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	databases := repo.NewDatabaseRepo(db)
	users := repo.NewDatabaseUserRepo(db)
	shared := claimName("own_user")
	require.NoError(t, databases.Create(t.Context(), &models.Database{
		AccountID: accountID, Name: claimName("own_one"), Engine: "mariadb", Username: shared,
	}))
	require.NoError(t, databases.Create(t.Context(), &models.Database{
		AccountID: accountID, Name: claimName("own_two"), Engine: "mariadb", Username: shared,
	}), "one account may own several databases through the same user")
	require.NoError(t, users.Create(t.Context(), &models.DatabaseUser{
		AccountID: accountID, Engine: "postgresql", Username: shared,
	}), "the account's own user name stays usable on another engine")
}

func TestDatabaseRepo_ClaimOutlivesTheRowButNotTheAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	owner, cleanupOwner := seedDatabaseTestAccount(t, db)
	other, cleanupOther := seedDatabaseTestAccount(t, db)
	defer cleanupOther()

	databases := repo.NewDatabaseRepo(db)
	name := claimName("released_db")
	user := claimName("released_u")
	row := &models.Database{AccountID: owner, Name: name, Engine: "mariadb", Username: user}
	require.NoError(t, databases.Create(t.Context(), row))
	require.NoError(t, databases.Delete(t.Context(), row.ID))

	err := databases.Create(t.Context(), &models.Database{AccountID: other, Name: name, Engine: "mariadb", Username: claimName("x")})
	assert.ErrorIs(t, err, repo.ErrDatabaseNameTaken, "the agent may not have dropped the old database yet")

	again := &models.Database{AccountID: owner, Name: name, Engine: "mariadb", Username: user}
	require.NoError(t, databases.Create(t.Context(), again), "the owning account keeps its name after deleting the row")

	cleanupOwner()
	require.NoError(t, databases.Create(t.Context(), &models.Database{AccountID: other, Name: name, Engine: "mariadb", Username: user}),
		"deleting the account releases its names")
}

func TestDatabaseRepo_SameAccountDuplicateStaysAUniqueViolation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// The app installer relies on a same-account duplicate still surfacing
	// as SQLSTATE 23505 so a concurrent shared-database create can re-fetch
	// the winner's row.
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	databases := repo.NewDatabaseRepo(db)
	name := claimName("dup_db")
	require.NoError(t, databases.Create(t.Context(), &models.Database{AccountID: accountID, Name: name, Engine: "mariadb"}))
	err := databases.Create(t.Context(), &models.Database{AccountID: accountID, Name: name, Engine: "mariadb"})
	require.Error(t, err)
	assert.False(t, errors.Is(err, repo.ErrDatabaseNameTaken), "the account owns the claim; the row itself is the duplicate")
	assert.Contains(t, err.Error(), "23505")
}

func TestDatabaseRepo_ConcurrentOwnerAndUserClaims(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	owner, cleanupOwner := seedDatabaseTestAccount(t, db)
	defer cleanupOwner()
	other, cleanupOther := seedDatabaseTestAccount(t, db)
	defer cleanupOther()

	name, username := claimName("race_db"), claimName("race_user")
	errs := make([]error, 2)
	start := make(chan struct{})
	var done sync.WaitGroup
	done.Add(2)
	go func() {
		defer done.Done()
		<-start
		errs[0] = repo.NewDatabaseRepo(db).Create(t.Context(), &models.Database{
			AccountID: owner, Name: name, Engine: "mariadb", Username: username,
		})
	}()
	go func() {
		defer done.Done()
		<-start
		errs[1] = repo.NewDatabaseUserRepo(db).Create(t.Context(), &models.DatabaseUser{
			AccountID: other, Engine: "postgresql", Username: strings.ToUpper(username),
		})
	}()
	close(start)
	done.Wait()

	winner, loser := owner, other
	if errs[0] != nil {
		winner, loser = other, owner
		require.ErrorIs(t, errs[0], repo.ErrDatabaseUserTaken)
		require.NoError(t, errs[1])
	} else {
		require.ErrorIs(t, errs[1], repo.ErrDatabaseUserTaken)
	}
	var holder uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT account_id FROM database_identifier_claims
		WHERE kind = 'user' AND name = $1`, username).Scan(&holder))
	assert.Equal(t, winner, holder)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM database_identifier_claims WHERE account_id = $1`, loser).Scan(&count))
	assert.Zero(t, count, "a refused create must roll back every claim, including its database name")
	require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM databases WHERE account_id = $1)
		+ (SELECT count(*) FROM database_users WHERE account_id = $1)`, loser).Scan(&count))
	assert.Zero(t, count, "the loser must not retain a resource row")
}
