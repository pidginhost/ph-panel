package account

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestClusterTenantDBHost(t *testing.T) {
	tests := []struct {
		name    string
		cluster *models.DbCluster
		engine  string
		want    string
	}{
		{
			name:    "nil cluster keeps node-local",
			cluster: nil,
			engine:  "mariadb",
			want:    "",
		},
		{
			name: "engine mismatch keeps node-local (postgres cluster, mariadb db)",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEnginePostgreSQL,
				EndpointHost: "vip.db.internal",
				WritePort:    5000,
				Status:       models.DbClusterStatusActive,
			},
			engine: "mariadb",
			want:   "",
		},
		{
			name: "engine match active emits vip:write_port",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEnginePostgreSQL,
				EndpointHost: "vip.db.internal",
				WritePort:    5000,
				Status:       models.DbClusterStatusActive,
			},
			engine: "postgresql",
			want:   "vip.db.internal:5000",
		},
		{
			name: "postgres alias matches postgresql cluster",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEnginePostgreSQL,
				EndpointHost: "10.0.0.5",
				WritePort:    6432,
				Status:       models.DbClusterStatusActive,
			},
			engine: "postgres",
			want:   "10.0.0.5:6432",
		},
		{
			name: "endpoint host is trimmed before joining port",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEnginePostgreSQL,
				EndpointHost: " dbvip.internal ",
				WritePort:    6432,
				Status:       models.DbClusterStatusActive,
			},
			engine: "postgresql",
			want:   "dbvip.internal:6432",
		},
		{
			name: "mariadb cluster keeps node-local until remote app auth exists",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEngineMariaDB,
				EndpointHost: "10.0.0.9",
				WritePort:    5000,
				Status:       models.DbClusterStatusActive,
			},
			engine: "mysql",
			want:   "",
		},
		{
			name: "disabled cluster keeps node-local",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEngineMariaDB,
				EndpointHost: "10.0.0.9",
				WritePort:    5000,
				Status:       models.DbClusterStatusDisabled,
			},
			engine: "mariadb",
			want:   "",
		},
		{
			name: "empty endpoint host keeps node-local",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEngineMariaDB,
				EndpointHost: "",
				WritePort:    5000,
				Status:       models.DbClusterStatusActive,
			},
			engine: "mariadb",
			want:   "",
		},
		{
			name: "non-positive write port keeps node-local",
			cluster: &models.DbCluster{
				Engine:       models.DbClusterEngineMariaDB,
				EndpointHost: "10.0.0.9",
				WritePort:    0,
				Status:       models.DbClusterStatusActive,
			},
			engine: "mariadb",
			want:   "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, clusterTenantDBHost(tc.cluster, tc.engine))
		})
	}
}

func TestNormalizeDBEngine(t *testing.T) {
	assert.Equal(t, models.DbClusterEngineMariaDB, normalizeDBEngine("mysql"))
	assert.Equal(t, models.DbClusterEngineMariaDB, normalizeDBEngine("MariaDB"))
	assert.Equal(t, models.DbClusterEnginePostgreSQL, normalizeDBEngine(" Postgres "))
	assert.Equal(t, models.DbClusterEnginePostgreSQL, normalizeDBEngine("postgresql"))
	assert.Equal(t, "mongodb", normalizeDBEngine("MongoDB"))
}

func TestSplitDBHost(t *testing.T) {
	tests := []struct {
		name     string
		hostport string
		wantHost string
		wantPort int
	}{
		{name: "node-local host has no port", hostport: nodeLocalDBHost, wantHost: "localhost"},
		{name: "cluster endpoint", hostport: "vip.db.internal:5000", wantHost: "vip.db.internal", wantPort: 5000},
		{name: "default port is left out", hostport: "vip.db.internal:5432", wantHost: "vip.db.internal"},
		{name: "ipv6 endpoint", hostport: "[2001:db8::1]:5000", wantHost: "2001:db8::1", wantPort: 5000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, port := splitDBHost(tt.hostport)
			assert.Equal(t, tt.wantHost, host)
			assert.Equal(t, tt.wantPort, port)
		})
	}
}
