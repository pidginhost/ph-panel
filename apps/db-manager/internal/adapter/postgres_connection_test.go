package adapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostgresConnectionsPreserveCredentialsAndDatabase(t *testing.T) {
	t.Setenv("PGPASSFILE", filepath.Join(t.TempDir(), "pgpass"))
	t.Setenv("PGCONNECT_TIMEOUT", "2")
	for _, tc := range []struct {
		name     string
		username string
		password string
		database string
	}{
		{"plain", "operator", "secret", "tenant"},
		{"backslashes", `operator\name`, `pass\word`, `tenant\db`},
		{"quoted values", "operator name", `pass\'word user=attacker`, "tenant 'db"},
		{"empty password", "operator", "", "tenant"},
	} {
		for _, switchDB := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/switch=%t", tc.name, switchDB), func(t *testing.T) {
				listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, listener.Close()) })
				require.NoError(t, listener.SetDeadline(time.Now().Add(5*time.Second)))
				addr := listener.Addr().(*net.TCPAddr)
				cfg := PostgresConfig{
					Host: addr.IP.String(), Port: addr.Port,
					Username: tc.username, Password: tc.password,
					Database: tc.database, SSLMode: "disable",
				}
				done := make(chan error, 1)
				go func(cfg PostgresConfig) { done <- checkPostgresStartup(listener, cfg) }(cfg)

				if switchDB {
					cfg.Database = "initial"
					a := &PostgresAdapter{cfg: cfg}
					_, err = a.connFor(tc.database)
				} else {
					_, err = NewPostgresAdapter(cfg)
				}
				var pgErr *pgconn.PgError
				if assert.ErrorAs(t, err, &pgErr) {
					assert.Equal(t, "28000", pgErr.Code)
					assert.Equal(t, "startup captured", pgErr.Message)
				}
				// Unblock Accept if a malformed DSN failed before dialing.
				require.NoError(t, listener.SetDeadline(time.Now()))
				require.NoError(t, <-done)
			})
		}
	}
}

// Reject after authentication so both connection paths exercise the real pgx
// encoder without needing a running database or implementing query handling.
func checkPostgresStartup(listener net.Listener, want PostgresConfig) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close() //nolint:errcheck
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	backend := pgproto3.NewBackend(conn, conn)
	msg, err := backend.ReceiveStartupMessage()
	if err != nil {
		return err
	}
	startup, ok := msg.(*pgproto3.StartupMessage)
	if !ok {
		return fmt.Errorf("unexpected startup message %T", msg)
	}
	backend.Send(&pgproto3.AuthenticationCleartextPassword{})
	if err := backend.Flush(); err != nil {
		return err
	}
	msg, err = backend.Receive()
	if err != nil {
		return err
	}
	password, ok := msg.(*pgproto3.PasswordMessage)
	if !ok {
		return fmt.Errorf("unexpected password message %T", msg)
	}
	backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28000", Message: "startup captured"})
	if err := backend.Flush(); err != nil {
		return err
	}
	if startup.Parameters["user"] != want.Username || startup.Parameters["database"] != want.Database || password.Password != want.Password {
		return errors.New("connection changed the supplied username, password or database")
	}
	return nil
}

func TestPostgresConnectionStringPreservesValues(t *testing.T) {
	for _, value := range []string{"", "space in value", `quote'and\slash`, "value host=127.0.0.2", "+?&#/=%"} {
		t.Run(value, func(t *testing.T) {
			cfg := PostgresConfig{
				Host: "::1", Port: 5432, Username: "tenant " + value,
				Password: value, SSLMode: "disable",
			}
			parsed, err := pgx.ParseConfig(postgresDSN(cfg, "db "+value))
			require.NoError(t, err)
			assert.Equal(t, cfg.Host, parsed.Host)
			assert.Equal(t, uint16(cfg.Port), parsed.Port)
			assert.Equal(t, cfg.Username, parsed.User)
			assert.Equal(t, value, parsed.Password)
			assert.Equal(t, "db "+value, parsed.Database)
			assert.Nil(t, parsed.TLSConfig)
		})
	}
}

func openPostgresConnectionTest(t *testing.T) *PostgresAdapter {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := loadTestEnv()
	a, err := NewPostgresAdapter(PostgresConfig{
		Host: env.pgHost, Port: env.pgPort,
		Username: env.pgUser, Password: env.pgPass, SSLMode: "disable",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	return a
}

func TestPostgresConnectionPreservesCredentials(t *testing.T) {
	a := openPostgresConnectionTest(t)
	for _, tc := range []struct{ name, username, password string }{
		{"password-space", "tenant_", "space in password"},
		{"password-quote", "tenant_", `quote'and\slash`},
		{"password-option", "tenant_", "secret host=127.0.0.2"},
		{"username-space", "tenant ", "plain-password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			username := fmt.Sprintf("%s%d", tc.username, time.Now().UnixNano())
			password := tc.password
			_, err := a.db.ExecContext(t.Context(), "CREATE ROLE "+a.quoteIdent(username)+" LOGIN PASSWORD '"+strings.ReplaceAll(password, "'", "''")+"'")
			require.NoError(t, err)
			t.Cleanup(func() {
				_, err := a.db.ExecContext(context.Background(), "DROP ROLE "+a.quoteIdent(username))
				require.NoError(t, err)
			})
			cfg := a.cfg
			cfg.Username, cfg.Password = username, password
			connection, err := NewPostgresAdapter(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, connection.Close()) })
			var user string
			require.NoError(t, connection.db.QueryRowContext(t.Context(), "SELECT current_user").Scan(&user))
			assert.Equal(t, username, user)
		})
	}
}

func TestPostgresConnectionPreservesDatabaseName(t *testing.T) {
	a := openPostgresConnectionTest(t)
	name := fmt.Sprintf(`db_%d host=127.0.0.2 ' \`, time.Now().UnixNano())
	require.NoError(t, a.CreateDatabase(t.Context(), name, "", ""))
	t.Cleanup(func() { require.NoError(t, a.DropDatabase(context.Background(), name)) })

	for _, initial := range []bool{true, false} {
		t.Run(fmt.Sprintf("initial=%t", initial), func(t *testing.T) {
			var db *sql.DB
			if initial {
				cfg := a.cfg
				cfg.Database = name
				connection, err := NewPostgresAdapter(cfg)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, connection.Close()) })
				db = connection.db
			} else {
				var err error
				db, err = a.connFor(name)
				require.NoError(t, err)
			}
			var database string
			require.NoError(t, db.QueryRowContext(t.Context(), "SELECT current_database()").Scan(&database))
			assert.Equal(t, name, database)
		})
	}
}

func TestPostgresConnectionPoolLifecycle(t *testing.T) {
	a := openPostgresConnectionTest(t)
	name := fmt.Sprintf("db_%d", time.Now().UnixNano())
	require.NoError(t, a.CreateDatabase(t.Context(), name, "", ""))
	// Use a separate owner so cleanup still works after closing the session.
	owner := openPostgresConnectionTest(t)
	t.Cleanup(func() { require.NoError(t, owner.DropDatabase(context.Background(), name)) })

	const callers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	pools := make([]*sql.DB, callers)
	for i := range pools {
		wg.Go(func() {
			<-start
			pool, err := a.connFor(name)
			assert.NoError(t, err)
			pools[i] = pool
		})
	}
	close(start)
	wg.Wait()
	require.NotNil(t, pools[0])
	for _, pool := range pools {
		assert.Same(t, pools[0], pool, "concurrent requests must share one database pool")
	}
	require.NoError(t, a.Close())
	for _, database := range []string{"", a.cfg.Database, name, "template1"} {
		pool, err := a.connFor(database)
		assert.Error(t, err, "closed adapters must not return or reopen a pool")
		assert.Nil(t, pool)
	}
}
