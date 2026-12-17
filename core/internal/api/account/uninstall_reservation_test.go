package account_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestUninstallLocksInstallRecordDuringRemoval(t *testing.T) {
	t.Run("app", func(t *testing.T) {
		f := setupFolderFixture(t)
		row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("locked"))), "/blog")
		var lockErr error
		f.stub.uninstallHook = func() {
			_, lockErr = f.db.ExecContext(t.Context(), "SELECT 1 FROM installed_apps WHERE id = $1 FOR UPDATE NOWAIT", row.ID)
		}
		require.Equal(t, http.StatusOK, f.uninstall(t, row.ID, "").Code)
		require.ErrorContains(t, lockErr, "could not obtain lock")
		require.False(t, f.rowExists(t, row.ID))
	})
	t.Run("WordPress", func(t *testing.T) {
		f := setupWPFixture(t)
		db := f.installWP(t, "/blog")
		var lockErr error
		f.node.onUninstall = func() {
			_, lockErr = f.db.ExecContext(t.Context(), "SELECT 1 FROM databases WHERE account_id = $1 AND name = $2 FOR UPDATE NOWAIT", f.accountID, db)
		}
		require.Equal(t, http.StatusOK, f.uninstallWP(t, "/blog", "").Code)
		require.ErrorContains(t, lockErr, "could not obtain lock")
		f.requireGone(t, db)
	})
}

func TestUninstallAppChecksUnlinkedDatabaseAfterMove(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		shared     bool
	}{
		{"nested path", "/news/blog/shop", true},
		{"sibling path", "/news/blogger", false},
		{"relative subdomain folder", "public_html/news/blog/shop", true},
		{"absolute subdomain folder", "$HOME/public_html/news/blog/shop", true},
		{"absolute sibling folder", "$HOME/public_html/news/blog-old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("moved"))), "/news/blog")
			account, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
			require.NoError(t, err)
			dbPath := strings.ReplaceAll(tc.path, "$HOME", account.HomeDir)
			// A per-install database can outlive a failed provisioning attempt.
			name := "app_" + uuid.NewString()[:8]
			require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{
				AccountID: f.accountID, DomainID: &row.DomainID, InstallPath: dbPath,
				Name: name, Username: name, Engine: "mariadb",
			}))
			f.setRoot(t, "sites/new")
			rec := f.uninstall(t, row.ID, "")
			if !tc.shared {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Len(t, f.stub.snapUninstallReqs(), 1)
				return
			}
			require.Equal(t, http.StatusConflict, rec.Code)
			requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
			require.Empty(t, f.stub.snapUninstallReqs())
			require.True(t, f.rowExists(t, row.ID))
		})
	}
}
