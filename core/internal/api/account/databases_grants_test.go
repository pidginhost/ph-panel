package account_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// cPanel imports store databases and users as "mysql" while the panel
// creates "mariadb" ones. Both run on the same server, so a user of either
// spelling can be granted a database of the other.
func TestDatabaseUserGrantsTreatMySQLAndMariaDBAsOneEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newDBNamingFixture(t)
	suffix := uniqueSuffix()

	createDatabase := func(engine string) string {
		t.Helper()
		status, body := f.post(t, "/databases", map[string]string{
			"name": f.prefix + engine[:2] + "_" + suffix, "engine": engine, "username": f.prefix + engine[:2] + "o_" + suffix,
		})
		require.Equal(t, http.StatusCreated, status, body)
		var resp struct {
			Data struct {
				Database struct {
					ID string `json:"id"`
				} `json:"database"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &resp))
		return resp.Data.Database.ID
	}
	mysqlDB := createDatabase("mysql")
	postgresDB := createDatabase("postgresql")

	status, body := f.post(t, "/database-users", map[string]string{"engine": "mariadb", "username": f.prefix + "gr_" + suffix})
	require.Equal(t, http.StatusCreated, status, body)
	var created struct {
		Data struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	grant := func(databaseID string) (int, string) {
		t.Helper()
		rec := doJSON(t, f.router, f.token, http.MethodPut, "/database-users/"+created.Data.User.ID+"/grants",
			`{"grants":[{"database_id":"`+databaseID+`","privileges":["SELECT"]}]}`)
		return rec.Code, rec.Body.String()
	}

	status, body = grant(postgresDB)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Contains(t, body, "database_engine_mismatch")

	before := len(f.events.snapshot())
	status, body = grant(mysqlDB)
	require.Equal(t, http.StatusOK, status, body)
	events := f.events.snapshot()
	require.Len(t, events, before+1)
	updated := events[len(events)-1]
	assert.Equal(t, service.EventDatabaseUserUpdated, updated.Type)
	require.NotNil(t, updated.DatabaseUser)
	require.Len(t, updated.DatabaseUser.Grants, 1)
	assert.Equal(t, mysqlDB, updated.DatabaseUser.Grants[0].DatabaseID.String())
}
