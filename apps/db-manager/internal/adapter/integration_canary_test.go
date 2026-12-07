package adapter

import (
	"context"
	"database/sql"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/testutil"
)

// TestIntegrationServicesReachable is the integration-suite canary.
//
// The job runs it before the suite so first-boot delays do not cause
// connection failures. Required integration tests also fail on connection
// errors after this check; readiness alone cannot guarantee availability.
func TestIntegrationServicesReachable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	if os.Getenv("PHPANEL_INTEGRATION") == "" {
		t.Skip("PHPANEL_INTEGRATION not set; live databases are optional outside the CI integration job")
	}
	env := loadTestEnv()
	mysqlDSN := func(host string, port int, user, password string) string {
		cfg := mysql.NewConfig()
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
		cfg.User, cfg.Passwd = user, password
		// MySQL's initial handshake also needs a read deadline.
		cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 5*time.Second, 5*time.Second, 5*time.Second
		return cfg.FormatDSN()
	}
	services := []struct {
		name, driver, dsn string
	}{
		{"mysql", "mysql", mysqlDSN(env.mysqlHost, env.mysqlPort, env.mysqlUser, env.mysqlPass)},
		{"mariadb", "mysql", mysqlDSN(env.mariaHost, env.mariaPort, env.mariaUser, env.mariaPass)},
		{"postgresql", "pgx", postgresDSN(PostgresConfig{
			Host: env.pgHost, Port: env.pgPort,
			Username: env.pgUser, Password: env.pgPass, SSLMode: "disable",
		}, "postgres")},
	}
	for _, svc := range services {
		t.Run(svc.name, func(t *testing.T) {
			db, err := sql.Open(svc.driver, svc.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			require.NoError(t, testutil.WaitForService(ctx, 2*time.Second, db.PingContext),
				"%s unreachable while PHPANEL_INTEGRATION is set", svc.name)
		})
	}
}
