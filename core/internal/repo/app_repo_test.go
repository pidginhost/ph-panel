package repo_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAppConnectionRepoReadsNullableFields(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	accountID, _, cleanup := seedInstalledAppAccount(t, db)
	t.Cleanup(cleanup)
	conns := repo.NewAppConnectionRepo(db)

	for _, tc := range []struct {
		name         string
		username     any
		rootPath     any
		wantUsername string
		wantRootPath string
	}{
		{"null username", nil, "/tenant", "", "/tenant"},
		{"null root path", "tenant", nil, "tenant", ""},
		{"both null", nil, nil, "", ""},
		{"both present", "tenant", "/tenant", "tenant", "/tenant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(`INSERT INTO app_connections
				(account_id, app, protocol, host, port, username, root_path)
				VALUES ($1, 'file-manager', 'ftp', 'ftp.example.test', 21, $2, $3)
				ON CONFLICT (account_id, app) DO UPDATE SET username = $2, root_path = $3`,
				accountID, tc.username, tc.rootPath)
			require.NoError(t, err)

			t.Run("find", func(t *testing.T) {
				conn, err := conns.FindByAccountAndApp(t.Context(), accountID, "file-manager")
				require.NoError(t, err)
				require.NotNil(t, conn)
				assert.Equal(t, tc.wantUsername, conn.Username)
				assert.Equal(t, tc.wantRootPath, conn.RootPath)
				assert.Equal(t, "ftp", conn.Protocol)
			})
			t.Run("list", func(t *testing.T) {
				rows, err := conns.ListByAccount(t.Context(), accountID)
				require.NoError(t, err)
				require.Len(t, rows, 1)
				assert.Equal(t, tc.wantUsername, rows[0].Username)
				assert.Equal(t, tc.wantRootPath, rows[0].RootPath)
				assert.Equal(t, "ftp", rows[0].Protocol)
			})
		})
	}

	conn, err := conns.FindByAccountAndApp(t.Context(), accountID, "db-manager")
	require.NoError(t, err)
	assert.Nil(t, conn)
}
