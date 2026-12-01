package api

import (
	"net"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdapterFromCredentialsConnectsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	setting := func(key, fallback string) string {
		if value, ok := os.LookupEnv(key); ok {
			return value
		}
		return fallback
	}
	port, err := strconv.Atoi(setting("TEST_PG_PORT", "5433"))
	require.NoError(t, err)
	username := setting("TEST_PG_USER", "testuser")
	a, err := adapterFromCredentials(map[string]any{
		"driver":   "postgresql",
		"host":     setting("TEST_PG_HOST", "127.0.0.1"),
		"port":     float64(port),
		"username": username,
		"password": setting("TEST_PG_PASS", "testpass"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	assert.Equal(t, "postgresql", a.DriverName())
	result, err := a.ExecuteQuery(t.Context(), "", "SELECT current_user AS username")
	require.NoError(t, err)
	require.Len(t, result.Rows, 1)
	assert.Equal(t, username, result.Rows[0]["username"])
}

// A stored connection reaches this app in the shape core builds for it (see
// docs/app-contracts.md): the driver name under "driver", numbers decoded as
// float64. That shape must select the direct adapter for the driver; the
// connection must reach the requested address, not fail while parsing the DSN.
func TestAdapterFromCredentialsSelectsDriverFromStoredConnection(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
			require.NoError(t, err)
			address := listener.Addr().(*net.TCPAddr)
			require.NoError(t, listener.Close())
			for _, driver := range []string{"mysql", "postgresql"} {
				t.Run(driver, func(t *testing.T) {
					a, err := adapterFromCredentials(map[string]any{
						"driver":           driver,
						"host":             host,
						"port":             float64(address.Port),
						"username":         "tenant",
						"password":         "",
						"origin_panel_url": "https://panel.example.test",
					})
					require.Error(t, err)
					assert.Nil(t, a)
					var dialErr *net.OpError
					require.ErrorAs(t, err, &dialErr)
					assert.Equal(t, "dial", dialErr.Op)
					require.NotNil(t, dialErr.Addr)
					assert.Equal(t, address.String(), dialErr.Addr.String())
				})
			}
		})
	}
}

// The driver name under "protocol" is not the contract: "protocol" only
// selects the agent session.
func TestAdapterFromCredentialsIgnoresDriverNameInProtocol(t *testing.T) {
	a, err := adapterFromCredentials(map[string]any{
		"protocol": "mysql",
		"host":     "127.0.0.1",
		"port":     float64(1),
	})
	require.Error(t, err)
	assert.Nil(t, a)
	assert.Contains(t, err.Error(), "unsupported driver")
}
