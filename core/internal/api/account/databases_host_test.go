package account_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type databaseHostDTO struct {
	Name string `json:"name"`
	Host string `json:"host"`
	Port int    `json:"port"`
}

func listDatabaseHosts(t *testing.T, f *dbNamingFixture) map[string]databaseHostDTO {
	t.Helper()
	rec := doJSON(t, f.router, f.token, http.MethodGet, "/databases", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data []databaseHostDTO `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	out := make(map[string]databaseHostDTO, len(resp.Data))
	for _, d := range resp.Data {
		out[d.Name] = d
	}
	return out
}

// The customer must be told where to connect. A database on the node is at
// localhost; a PostgreSQL database of an account placed on an HA cluster is
// at the cluster endpoint, and a MariaDB one of the same account is not.
func TestDatabaseResponsesCarryTheConnectionHost(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	// Placement may have picked a cluster already. Exercise the node-local case first.
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET db_cluster_id = NULL WHERE id = $1`, f.account)
	require.NoError(t, err)
	suffix := uniqueSuffix()
	maria := f.prefix + "ma_" + suffix
	postgres := f.prefix + "pg_" + suffix

	status, body := f.post(t, "/databases", map[string]string{"name": maria, "engine": "mariadb", "username": f.prefix + "mo_" + suffix})
	require.Equal(t, http.StatusCreated, status, body)
	var created struct {
		Data struct {
			Database databaseHostDTO `json:"database"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	assert.Equal(t, databaseHostDTO{Name: maria, Host: "localhost"}, created.Data.Database)

	require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{
		AccountID: f.account, Name: postgres, Engine: "postgresql", Username: f.prefix + "po_" + suffix,
	}))
	// Another account's database must not show up in the caller's list.
	foreign, _, _ := f.seedForeignRow(t)

	hosts := listDatabaseHosts(t, f)
	assert.Equal(t, map[string]databaseHostDTO{
		maria:    {Name: maria, Host: "localhost"},
		postgres: {Name: postgres, Host: "localhost"},
	}, hosts)
	assert.NotContains(t, hosts, foreign)

	cluster := &models.DbCluster{
		Name:         "host-test-" + suffix,
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "dbvip.internal",
		WritePort:    5000,
		ReadPort:     5001,
		Status:       models.DbClusterStatusActive,
	}
	require.NoError(t, repo.NewDbClusterRepo(f.db).Create(t.Context(), cluster))
	t.Cleanup(func() {
		_, _ = f.db.Exec(`UPDATE accounts SET db_cluster_id = NULL WHERE id = $1`, f.account)
		_, _ = f.db.Exec(`DELETE FROM db_clusters WHERE id = $1`, cluster.ID)
	})
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET db_cluster_id = $1 WHERE id = $2`, cluster.ID, f.account)
	require.NoError(t, err)

	assert.Equal(t, map[string]databaseHostDTO{
		maria:    {Name: maria, Host: "localhost"},
		postgres: {Name: postgres, Host: "dbvip.internal", Port: 5000},
	}, listDatabaseHosts(t, f))

	t.Run("an unreadable cluster cannot be reported as localhost", func(t *testing.T) {
		// Shadow the cluster inventory only on this fixture connection.
		f.db.SetMaxOpenConns(1)
		_, err := f.db.Exec(`CREATE TEMP VIEW db_clusters AS SELECT id FROM public.db_clusters`)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := f.db.Exec(`DROP VIEW pg_temp.db_clusters`)
			require.NoError(t, err)
		})

		rec := doJSON(t, f.router, f.token, http.MethodGet, "/databases", "")
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		name := f.prefix + "new_" + suffix
		status, _ := f.post(t, "/databases", map[string]string{
			"name": name, "engine": "postgresql", "username": f.prefix + "use_" + suffix,
		})
		assert.Equal(t, http.StatusInternalServerError, status)
		assert.False(t, f.accountHasDatabase(t, name))
	})
}
