package account

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestRestoreStartErrorClusterMigrationConflict(t *testing.T) {
	status, code := restoreStartError(fmt.Errorf("claim account: %w", repo.ErrDbClusterMigrationInProgress))
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "db_cluster_migration_in_progress", code)
}
