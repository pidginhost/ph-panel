package cpanel_test

import (
	"database/sql"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestRepoSatisfiesTheMigrationInterfaces pins the seam the fakes cannot: the
// phase tests all run against in-memory doubles, so a repository method that
// drifted from the interface would go unnoticed until the runner was wired up
// in production.
func TestRepoSatisfiesTheMigrationInterfaces(t *testing.T) {
	var db *sql.DB // nil is fine: nothing is called, only the types are checked.
	r := repo.NewCpanelMigrationRepo(db)

	var _ cpanel.MigrationStore = r
	var _ cpanel.MigrationQueue = r
	var _ cpanel.PhaseRunner = (*cpanel.MigrationService)(nil)
}
