package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/dbident"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// databaseEventRecorder captures the database events a handler emits. The
// agent push hooks subscribe to the same events, so "no event" means the
// agent never hears about the name.
type databaseEventRecorder struct {
	mu     sync.Mutex
	events []service.Event
}

func (r *databaseEventRecorder) record(_ context.Context, e service.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *databaseEventRecorder) snapshot() []service.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]service.Event(nil), r.events...)
}

// dbNamingFixture is two accounts on one router: the caller and a second
// account whose names the caller must not be able to take.
type dbNamingFixture struct {
	router   *chi.Mux
	db       *sql.DB
	events   *databaseEventRecorder
	token    string
	account  uuid.UUID
	prefix   string
	other    uuid.UUID
	otherPfx string
}

func newDBNamingFixture(t *testing.T) *dbNamingFixture {
	t.Helper()
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	_, otherDB, otherUserID, otherAccountID := setupAccountRouter(t)
	otherDB.Close() //nolint:errcheck

	events := &databaseEventRecorder{}
	dispatcher := service.NewEventDispatcher()
	for _, et := range []service.EventType{
		service.EventDatabaseCreated, service.EventDatabaseUpdated, service.EventDatabaseDeleted,
		service.EventDatabaseUserCreated, service.EventDatabaseUserUpdated, service.EventDatabaseUserDeleted,
	} {
		dispatcher.On(et, events.record)
	}

	userRepo := repo.NewUserRepo(db)
	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, userRepo, nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	account.NewHandler(db, config.Load(), service.NewAuditLogger(db), dispatcher, nil).Routes(router)

	prefixOf := func(id uuid.UUID) string {
		user, err := userRepo.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.NotNil(t, user)
		return dbident.Prefix(user.Username)
	}
	return &dbNamingFixture{
		router:   router,
		db:       db,
		events:   events,
		token:    accountToken(t, userID),
		account:  accountID,
		prefix:   prefixOf(userID),
		other:    otherAccountID,
		otherPfx: prefixOf(otherUserID),
	}
}

func (f *dbNamingFixture) post(t *testing.T, path string, body any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	rec := doJSON(t, f.router, f.token, http.MethodPost, path, string(raw))
	return rec.Code, rec.Body.String()
}

func (f *dbNamingFixture) accountHasDatabase(t *testing.T, name string) bool {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM databases WHERE account_id = $1 AND name = $2`, f.account, name).Scan(&n))
	return n > 0
}

func (f *dbNamingFixture) accountHasDatabaseUser(t *testing.T, username string) bool {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM database_users WHERE account_id = $1 AND username = $2`, f.account, username).Scan(&n))
	return n > 0
}

// seedForeignRow gives the other account a row whose names start with the
// caller's prefix. Rows like this exist from before the prefix rule and
// from cPanel imports, so the prefix alone does not keep accounts apart.
func (f *dbNamingFixture) seedForeignRow(t *testing.T) (name, owner, user string) {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	name = f.prefix + "legacy_" + suffix
	owner = f.prefix + "legacy_owner_" + suffix
	user = f.prefix + "legacy_user_" + suffix
	require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{
		AccountID: f.other, Name: name, Engine: "mariadb", Username: owner,
	}))
	require.NoError(t, repo.NewDatabaseUserRepo(f.db).Create(t.Context(), &models.DatabaseUser{
		AccountID: f.other, Engine: "mariadb", Username: user,
	}))
	return name, owner, user
}

func uniqueSuffix() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
}

// accountDatabasePrefix reads the prefix new database names must carry from
// the naming endpoint, the same way the account SPA does.
func accountDatabasePrefix(t *testing.T, router *chi.Mux, token string) string {
	t.Helper()
	rec := doJSON(t, router, token, http.MethodGet, "/databases/naming", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Prefix string `json:"prefix"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	require.NotEmpty(t, resp.Data.Prefix)
	return resp.Data.Prefix
}

func TestDatabaseNamingReportsAccountPrefix(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)

	rec := doJSON(t, f.router, f.token, http.MethodGet, "/databases/naming", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Prefix string `json:"prefix"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, f.prefix, resp.Data.Prefix)
	// setupAccountRouter names accounts "acct-<hex>"; the hyphen cannot
	// appear in an unquoted SQL identifier.
	assert.True(t, strings.HasPrefix(resp.Data.Prefix, "acct_"), "prefix %q", resp.Data.Prefix)
	assert.NotContains(t, resp.Data.Prefix, "-")
}

func TestCreateDatabaseRefusesNamesOutsideTheAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	takenName, takenOwner, takenUser := f.seedForeignRow(t)

	cases := []struct {
		name     string
		body     map[string]string
		status   int
		errorHas string
	}{
		{name: "mysql schema", body: map[string]string{"name": "mysql", "engine": "mariadb", "username": f.prefix + "u1"}, status: 422, errorHas: "reserved"},
		{name: "information_schema", body: map[string]string{"name": "information_schema", "engine": "mariadb", "username": f.prefix + "u1"}, status: 422, errorHas: "reserved"},
		{name: "postgres database", body: map[string]string{"name": "postgres", "engine": "postgresql", "username": f.prefix + "u1"}, status: 422, errorHas: "reserved"},
		{name: "root owner", body: map[string]string{"name": f.prefix + "db1", "engine": "mariadb", "username": "root"}, status: 422, errorHas: "reserved"},
		{name: "postgres owner", body: map[string]string{"name": f.prefix + "db1", "engine": "postgresql", "username": "postgres"}, status: 422, errorHas: "reserved"},
		{name: "mysql socket owner", body: map[string]string{"name": f.prefix + "db1", "engine": "mariadb", "username": "mysql"}, status: 422, errorHas: "reserved"},
		{name: "predefined pg role", body: map[string]string{"name": f.prefix + "db1", "engine": "postgresql", "username": "pg_monitor"}, status: 422, errorHas: "reserved"},
		{name: "unprefixed name", body: map[string]string{"name": "blog", "engine": "mariadb", "username": f.prefix + "u1"}, status: 422, errorHas: "must start with"},
		{name: "unprefixed owner", body: map[string]string{"name": f.prefix + "db1", "engine": "mariadb", "username": "blog_user"}, status: 422, errorHas: "must start with"},
		{name: "other account prefix", body: map[string]string{"name": f.otherPfx + "blog", "engine": "mariadb", "username": f.prefix + "u1"}, status: 422, errorHas: "must start with"},
		{name: "database of another account", body: map[string]string{"name": takenName, "engine": "mariadb", "username": f.prefix + "u1"}, status: 409, errorHas: "database_name_taken"},
		{name: "database of another account in other case", body: map[string]string{"name": f.prefix + strings.ToUpper(strings.TrimPrefix(takenName, f.prefix)), "engine": "mariadb", "username": f.prefix + "u1"}, status: 409, errorHas: "database_name_taken"},
		{name: "owner of another account", body: map[string]string{"name": f.prefix + "db1", "engine": "mariadb", "username": takenOwner}, status: 409, errorHas: "database_user_taken"},
		{name: "user of another account", body: map[string]string{"name": f.prefix + "db1", "engine": "mariadb", "username": takenUser}, status: 409, errorHas: "database_user_taken"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.events.snapshot())
			status, body := f.post(t, "/databases", tc.body)
			assert.Equal(t, tc.status, status, body)
			assert.Contains(t, body, tc.errorHas)
			assert.Len(t, f.events.snapshot(), before, "a refused database must not reach the agent")
			assert.False(t, f.accountHasDatabase(t, tc.body["name"]), "a refused database must not be stored")
		})
	}

	name, owner := f.prefix+"blog_"+uniqueSuffix(), f.prefix+"blog_u_"+uniqueSuffix()
	status, body := f.post(t, "/databases", map[string]string{"name": name, "engine": "mariadb", "username": owner})
	require.Equal(t, http.StatusCreated, status, body)
	events := f.events.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, service.EventDatabaseCreated, events[0].Type)
	require.NotNil(t, events[0].Database)
	assert.Equal(t, name, events[0].Database.Name)
	assert.Equal(t, owner, events[0].Database.Username)

	status, body = f.post(t, "/databases", map[string]string{"name": name, "engine": "mariadb", "username": owner})
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, "database_already_exists")
	assert.NotContains(t, body, "pq:", "the conflict must not leak the SQL error")
	assert.Len(t, f.events.snapshot(), 1)
}

func TestCreateDatabaseUserRefusesNamesOutsideTheAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	_, takenOwner, takenUser := f.seedForeignRow(t)

	cases := []struct {
		name     string
		username string
		engine   string
		status   int
		errorHas string
	}{
		{name: "root", username: "root", engine: "mariadb", status: 422, errorHas: "reserved"},
		{name: "mysql", username: "mysql", engine: "mariadb", status: 422, errorHas: "reserved"},
		{name: "mariadb.sys", username: "mariadb.sys", engine: "mariadb", status: 422, errorHas: "must start with a letter"},
		{name: "postgres", username: "postgres", engine: "postgresql", status: 422, errorHas: "reserved"},
		{name: "replicator", username: "replicator", engine: "postgresql", status: 422, errorHas: "reserved"},
		{name: "unprefixed", username: "reader", engine: "mariadb", status: 422, errorHas: "must start with"},
		{name: "other account prefix", username: f.otherPfx + "reader", engine: "mariadb", status: 422, errorHas: "must start with"},
		{name: "owner of another account", username: takenOwner, engine: "mariadb", status: 409, errorHas: "database_user_taken"},
		{name: "user of another account", username: takenUser, engine: "postgresql", status: 409, errorHas: "database_user_taken"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.events.snapshot())
			status, body := f.post(t, "/database-users", map[string]string{"engine": tc.engine, "username": tc.username})
			assert.Equal(t, tc.status, status, body)
			assert.Contains(t, body, tc.errorHas)
			assert.Len(t, f.events.snapshot(), before, "a refused user must not reach the agent")
			assert.False(t, f.accountHasDatabaseUser(t, tc.username), "a refused user must not be stored")
		})
	}

	username := f.prefix + "reader_" + uniqueSuffix()
	status, body := f.post(t, "/database-users", map[string]string{"engine": "mariadb", "username": username})
	require.Equal(t, http.StatusCreated, status, body)
	events := f.events.snapshot()
	require.Len(t, events, 1)
	assert.Equal(t, service.EventDatabaseUserCreated, events[0].Type)
	require.NotNil(t, events[0].DatabaseUser)
	assert.Equal(t, username, events[0].DatabaseUser.Username)

	status, body = f.post(t, "/database-users", map[string]string{"engine": "mariadb", "username": username})
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, "database_user_already_exists")
	assert.NotContains(t, body, "pq:")
	assert.Len(t, f.events.snapshot(), 1)
}

func TestCreateDatabaseEnforcesEngineLengthLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	fill := func(total int) string {
		return f.prefix + strings.Repeat("x", total-len(f.prefix))
	}

	status, body := f.post(t, "/databases", map[string]string{"name": fill(64), "engine": "postgresql", "username": f.prefix + "u"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "at most 63 characters")

	name := f.prefix + uniqueSuffix()
	name += strings.Repeat("y", 64-len(name))
	status, body = f.post(t, "/databases", map[string]string{"name": name, "engine": "mariadb", "username": f.prefix + "u_" + uniqueSuffix()})
	assert.Equal(t, http.StatusCreated, status, "MariaDB accepts 64-character names: %s", body)
}

func TestDatabaseNamingSupportsUnderscoreAndPGAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	for _, start := range []string{"_team_", "pg_team_"} {
		t.Run(start, func(t *testing.T) {
			username := start + uniqueSuffix()
			_, err := f.db.ExecContext(t.Context(), `UPDATE users SET username = $1
				WHERE id = (SELECT user_id FROM accounts WHERE id = $2)`, username, f.account)
			require.NoError(t, err)
			prefix := accountDatabasePrefix(t, f.router, f.token)
			require.Equal(t, "acct_"+username+"_", prefix)
			for _, engine := range []string{"mysql", "postgresql"} {
				name := prefix + engine
				status, body := f.post(t, "/databases", map[string]string{
					"name": name, "engine": engine, "username": name,
				})
				require.Equal(t, http.StatusCreated, status, body)
				require.True(t, f.accountHasDatabase(t, name))
				status, body = f.post(t, "/database-users", map[string]string{
					"engine": engine, "username": name + "_reader",
				})
				require.Equal(t, http.StatusCreated, status, body)
				require.True(t, f.accountHasDatabaseUser(t, name+"_reader"))
			}
		})
	}
}
