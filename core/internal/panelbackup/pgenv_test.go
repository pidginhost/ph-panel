package panelbackup

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPGConn_ParsesDSNIntoLibpqEnv(t *testing.T) {
	conn, err := parsePGConn("postgres://alice:s3cr3t@db.internal:6543/paneldb?sslmode=require")
	require.NoError(t, err)

	assert.Equal(t, "paneldb", conn.Database)
	env := conn.Env()
	assert.Contains(t, env, "PGHOST=db.internal")
	assert.Contains(t, env, "PGPORT=6543")
	assert.Contains(t, env, "PGUSER=alice")
	assert.Contains(t, env, "PGPASSWORD=s3cr3t")
	assert.Contains(t, env, "PGDATABASE=paneldb")
	assert.Contains(t, env, "PGSSLMODE=require")
}

func TestPGConn_DefaultsPortWhenAbsent(t *testing.T) {
	conn, err := parsePGConn("postgres://bob@localhost/paneldb")
	require.NoError(t, err)

	env := conn.Env()
	assert.Contains(t, env, "PGPORT=5432")
	assert.Contains(t, env, "PGHOST=localhost")
	assert.Contains(t, env, "PGUSER=bob")
	// No password and no sslmode in the DSN: those entries must be absent
	// rather than emitted empty (an empty PGPASSWORD would override .pgpass).
	for _, e := range env {
		assert.NotEqual(t, "PGPASSWORD=", e)
		assert.NotEqual(t, "PGSSLMODE=", e)
	}
}

func TestPGConn_UsesLibpqQueryConnectionFields(t *testing.T) {
	dsn := "postgresql:///paneldb?host=%2Fvar%2Frun%2Fpostgresql" +
		"&user=alice&password=s3cr3t&sslmode=require"
	conn, err := parsePGConn(dsn)
	require.NoError(t, err)

	env := conn.Env()
	assert.Contains(t, env, "PGHOST=/var/run/postgresql")
	assert.Contains(t, env, "PGUSER=alice")
	assert.Contains(t, env, "PGPASSWORD=s3cr3t")
	assert.Contains(t, env, "PGSSLMODE=require")
}

func TestPGConn_UsesLibpqQueryDatabaseName(t *testing.T) {
	conn, err := parsePGConn("postgresql://db.internal?dbname=paneldb&user=alice")
	require.NoError(t, err)

	assert.Equal(t, "paneldb", conn.Database)
	env := conn.Env()
	assert.Contains(t, env, "PGHOST=db.internal")
	assert.Contains(t, env, "PGUSER=alice")
	assert.Contains(t, env, "PGDATABASE=paneldb")
}

func TestPGConn_PreservesLibpqQueryOptions(t *testing.T) {
	dsn := "postgresql://alice:s3cr3t@db.internal/paneldb?sslmode=verify-full" +
		"&sslrootcert=%2Fetc%2Fpg%2Fca.pem&target_session_attrs=read-write" +
		"&passfile=%2Fetc%2Fpgpass"
	conn, err := parsePGConn(dsn)
	require.NoError(t, err)

	env := conn.Env()
	assert.Contains(t, env, "PGSSLMODE=verify-full")
	assert.Contains(t, env, "PGSSLROOTCERT=/etc/pg/ca.pem")
	assert.Contains(t, env, "PGTARGETSESSIONATTRS=read-write")
	assert.Contains(t, env, "PGPASSFILE=/etc/pgpass")
}

func TestPGConn_OmitsEmptyHostAndUser(t *testing.T) {
	conn, err := parsePGConn("postgresql:///paneldb")
	require.NoError(t, err)

	env := conn.Env()
	for _, e := range env {
		assert.NotEqual(t, "PGHOST=", e)
		assert.NotEqual(t, "PGUSER=", e)
	}
	assert.Contains(t, env, "PGDATABASE=paneldb")
	assert.Contains(t, env, "PGPORT=5432")
}

func TestPGConn_NeverLeaksPasswordOutsideEnv(t *testing.T) {
	conn, err := parsePGConn("postgres://alice:s3cr3t@db.internal:6543/paneldb?sslmode=disable")
	require.NoError(t, err)
	// The database name is the only connection token callers may place on
	// a command line; everything secret must travel via Env().
	assert.Equal(t, "paneldb", conn.Database)
	assert.NotContains(t, conn.Database, "s3cr3t")
}

func TestPGConn_RejectsNonPostgresOrEmptyDB(t *testing.T) {
	_, err := parsePGConn("mysql://alice@localhost/paneldb")
	assert.Error(t, err)

	_, err = parsePGConn("postgres://alice@localhost/")
	assert.Error(t, err)

	_, err = parsePGConn("")
	assert.Error(t, err)
}
