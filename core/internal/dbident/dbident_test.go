package dbident_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dbident"
)

func TestReservedCoversServerAndHAIdentifiers(t *testing.T) {
	reserved := []string{
		"mysql", "information_schema", "performance_schema", "sys",
		"root", "mariadb.sys", "mysql.sys", "mysql.session", "mysql.infoschema",
		"postgres", "template0", "template1", "public",
		"replicator", "patroni", "pgbouncer",
		"pg_monitor", "pg_anything",
		// Case must not matter: lower_case_table_names=1 folds names on
		// MariaDB, and a tenant must not reach "mysql" by writing "MySQL".
		"MySQL", "ROOT", "Postgres", "PG_read_all_data",
	}
	for _, name := range reserved {
		assert.True(t, dbident.Reserved(name), "%q must be reserved", name)
	}

	allowed := []string{"alice_db", "mysqlx", "my_sql", "rootkit", "postgresql_app", "pg", "pgdata", "alice_pg_x"}
	for _, name := range allowed {
		assert.False(t, dbident.Reserved(name), "%q must not be reserved", name)
	}
}

func TestPrefixFromAccountUsername(t *testing.T) {
	tests := []struct {
		username string
		want     string
	}{
		{username: "alice", want: "alice_"},
		{username: "Alice", want: "alice_"},
		// Linux usernames may carry a hyphen; SQL identifiers may not.
		{username: "acct-1a2b3c4d", want: "acct_1a2b3c4d_"},
		{username: "bob.smith", want: "bob_smith_"},
		{username: "_team", want: "acct__team_"},
		{username: "pg", want: "acct_pg_"},
		{username: "pg_team", want: "acct_pg_team_"},
	}
	for _, tt := range tests {
		t.Run(tt.username, func(t *testing.T) {
			assert.Equal(t, tt.want, dbident.Prefix(tt.username))
		})
	}
	assert.Empty(t, dbident.Prefix(""), "an empty username has no prefix; callers must refuse it")
}

func TestMaxLengthPerEngine(t *testing.T) {
	assert.Equal(t, 64, dbident.MaxLength("mariadb"))
	assert.Equal(t, 64, dbident.MaxLength("mysql"))
	assert.Equal(t, 63, dbident.MaxLength("postgresql"))
	assert.Equal(t, 63, dbident.MaxLength("unknown"), "unknown engines get the strictest limit")
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name     string
		engine   string
		input    string
		wantErr  string
		reserved bool
	}{
		{name: "plain", engine: "mariadb", input: "jdoe_wp"},
		{name: "mixed case", engine: "mariadb", input: "A1"},
		{name: "too short", engine: "mariadb", input: "a", wantErr: "must start with a letter"},
		{name: "leading underscore", engine: "mariadb", input: "_hidden", wantErr: "must start with a letter"},
		{name: "leading digit", engine: "mariadb", input: "1db", wantErr: "must start with a letter"},
		{name: "hyphen", engine: "mariadb", input: "db-name", wantErr: "must start with a letter"},
		{name: "quote", engine: "mariadb", input: "db'x", wantErr: "must start with a letter"},
		{name: "mariadb max", engine: "mariadb", input: "a" + strings.Repeat("b", 63)},
		{name: "mariadb over max", engine: "mariadb", input: "a" + strings.Repeat("b", 64), wantErr: "at most 64 characters"},
		{name: "postgresql max", engine: "postgresql", input: "a" + strings.Repeat("b", 62)},
		{name: "postgresql over max", engine: "postgresql", input: "a" + strings.Repeat("b", 63), wantErr: "at most 63 characters"},
		{name: "reserved schema", engine: "mariadb", input: "mysql", wantErr: "reserved", reserved: true},
		{name: "reserved role", engine: "postgresql", input: "postgres", wantErr: "reserved", reserved: true},
		{name: "reserved prefix", engine: "postgresql", input: "pg_signal", wantErr: "reserved", reserved: true},
		{name: "shared database namespace", engine: "mariadb", input: "shared_2b17e0e55411", wantErr: "reserved", reserved: true},
		{name: "shared lookalike is fine", engine: "mariadb", input: "shared_blog"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := dbident.Validate(tt.engine, tt.input)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, tt.reserved, errors.Is(err, dbident.ErrReserved))
		})
	}
}

func TestValidateOwnedRequiresAccountPrefix(t *testing.T) {
	const prefix = "alice_"
	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{name: "prefixed", input: "alice_blog"},
		{name: "unprefixed", input: "blog", wantErr: `must start with "alice_"`},
		{name: "another account", input: "bob_blog", wantErr: `must start with "alice_"`},
		{name: "prefix only", input: "alice_", wantErr: `must start with "alice_"`},
		{name: "prefix case differs", input: "ALICE_blog", wantErr: `must start with "alice_"`},
		{name: "reserved wins over prefix", input: "mysql", wantErr: "reserved"},
		{name: "shape still applies", input: "alice_bad-name", wantErr: "must start with a letter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := dbident.ValidateOwned("mariadb", prefix, tt.input)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	err := dbident.ValidateOwned("mariadb", "", "alice_blog")
	require.Error(t, err, "an account without a usable prefix cannot own names")
}

func TestValidateOwnedLengthCountsThePrefix(t *testing.T) {
	prefix := dbident.Prefix(strings.Repeat("u", 32))
	suffix := strings.Repeat("x", 63-len(prefix))
	require.NoError(t, dbident.ValidateOwned("postgresql", prefix, prefix+suffix))
	err := dbident.ValidateOwned("postgresql", prefix, prefix+suffix+"x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most 63 characters")
}

func TestPrefixAllowsNamesForEverySupportedAccount(t *testing.T) {
	for _, username := range []string{"_team", "pg", "pg_team", "PG-team"} {
		t.Run(username, func(t *testing.T) {
			prefix := dbident.Prefix(username)
			for _, engine := range []string{"mysql", "mariadb", "postgresql"} {
				require.NoError(t, dbident.ValidateOwned(engine, prefix, prefix+"blog"))
				require.NoError(t, dbident.ValidateOwned(engine, prefix, prefix+"reader"))
			}
		})
	}
}

func TestExistingNamesDoNotRelaxCreationRules(t *testing.T) {
	for _, tc := range []struct{ engine, name string }{
		{"mysql", "postgres"}, {"mariadb", "pg_legacy"},
		{"postgresql", "mysql"}, {"mysql", "shared_0123456789ab"},
		{"postgresql", "pg_legacy"},
	} {
		t.Run(tc.engine+"/"+tc.name, func(t *testing.T) {
			require.NoError(t, dbident.ValidateExistingDatabase(tc.engine, tc.name))
			require.ErrorIs(t, dbident.Validate(tc.engine, tc.name), dbident.ErrReserved)
		})
	}
	for _, name := range []string{"mysql", "postgres"} {
		require.ErrorIs(t, dbident.ValidateExistingDatabase("unknown", name), dbident.ErrReserved)
	}
}
