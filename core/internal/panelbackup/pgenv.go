// Package panelbackup backs up and restores the panel node's own
// Postgres database. The existing BackupService covers per-tenant data
// on hosting nodes; the panel's control-plane database (accounts, PKI,
// nodes, …) was previously uncovered. This package shells out to
// pg_dump/pg_restore for the dump and restic for off-host storage,
// mirroring the agent's restic env contract so the same S3 repository
// layout and credentials apply.
package panelbackup

import (
	"fmt"
	"net/url"
	"strings"
)

// PGConn holds the libpq connection parameters parsed from a panel
// DATABASE_URL. The password and other secrets travel exclusively via
// Env() so they never reach a process command line (where
// /proc/<pid>/cmdline would leak them); only Database is safe to pass
// as a pg_dump/pg_restore argument.
type PGConn struct {
	Host     string
	Port     string
	User     string
	Password string
	Database string
	SSLMode  string
	ExtraEnv []string
}

var pgQueryEnv = []struct {
	query string
	env   string
}{
	{query: "channel_binding", env: "PGCHANNELBINDING"},
	{query: "connect_timeout", env: "PGCONNECT_TIMEOUT"},
	{query: "gssencmode", env: "PGGSSENCMODE"},
	{query: "options", env: "PGOPTIONS"},
	{query: "passfile", env: "PGPASSFILE"},
	{query: "service", env: "PGSERVICE"},
	{query: "servicefile", env: "PGSERVICEFILE"},
	{query: "sslcert", env: "PGSSLCERT"},
	{query: "sslcrl", env: "PGSSLCRL"},
	{query: "sslcrldir", env: "PGSSLCRLDIR"},
	{query: "sslkey", env: "PGSSLKEY"},
	{query: "sslpassword", env: "PGSSLPASSWORD"},
	{query: "sslrootcert", env: "PGSSLROOTCERT"},
	{query: "target_session_attrs", env: "PGTARGETSESSIONATTRS"},
}

// parsePGConn parses a postgres:// DSN into its connection parts. The
// scheme must be postgres/postgresql and a database name is required —
// a panel backup with no target database is always an operator error.
func parsePGConn(dsn string) (PGConn, error) {
	if strings.TrimSpace(dsn) == "" {
		return PGConn{}, fmt.Errorf("panelbackup: empty database URL")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return PGConn{}, fmt.Errorf("panelbackup: parse database URL: %w", err)
	}
	switch u.Scheme {
	case "postgres", "postgresql":
	default:
		return PGConn{}, fmt.Errorf("panelbackup: unsupported database URL scheme %q", u.Scheme)
	}

	q := u.Query()
	db := strings.TrimPrefix(u.Path, "/")
	if db == "" {
		db = q.Get("dbname")
	}
	if db == "" {
		return PGConn{}, fmt.Errorf("panelbackup: database URL has no database name")
	}

	conn := PGConn{
		Host:     u.Hostname(),
		Port:     u.Port(),
		User:     u.User.Username(),
		Database: db,
		SSLMode:  q.Get("sslmode"),
	}
	if pw, ok := u.User.Password(); ok {
		conn.Password = pw
	}
	if conn.Host == "" {
		conn.Host = q.Get("host")
	}
	if conn.Port == "" {
		conn.Port = q.Get("port")
	}
	if conn.User == "" {
		conn.User = q.Get("user")
	}
	if conn.Password == "" {
		conn.Password = q.Get("password")
	}
	for _, item := range pgQueryEnv {
		if value := q.Get(item.query); value != "" {
			conn.ExtraEnv = append(conn.ExtraEnv, item.env+"="+value)
		}
	}
	if conn.Port == "" {
		conn.Port = "5432"
	}
	return conn, nil
}

// Env returns the libpq environment variables for the connection.
// Empty optional fields (host, user, password, sslmode) are omitted
// rather than emitted blank: blank libpq env vars can override libpq's
// own defaults.
func (c PGConn) Env() []string {
	env := []string{
		"PGPORT=" + c.Port,
		"PGDATABASE=" + c.Database,
	}
	if c.Host != "" {
		env = append(env, "PGHOST="+c.Host)
	}
	if c.User != "" {
		env = append(env, "PGUSER="+c.User)
	}
	if c.Password != "" {
		env = append(env, "PGPASSWORD="+c.Password)
	}
	if c.SSLMode != "" {
		env = append(env, "PGSSLMODE="+c.SSLMode)
	}
	env = append(env, c.ExtraEnv...)
	return env
}
