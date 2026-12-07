package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestDbClusterMigrationPostErrorMapsNotFoundWithoutRawDetail(t *testing.T) {
	status, code := dbClusterMigrationPostError(fmt.Errorf("load account: %w", service.ErrDbClusterMigrationNotFound))
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, dbClusterMigrationNotFoundError, code)

	status, code = dbClusterMigrationPostError(errors.New("credential relay failed with seal key abcd"))
	require.Equal(t, http.StatusConflict, status)
	require.Equal(t, dbClusterMigrationFailedError, code)
}

func TestDbClusterMigrationWireRedactsStoredErrors(t *testing.T) {
	rawMigrationError := "relay credential failed: seal key abcd sealed credential efgh"
	rawDatabaseError := "import failed: sealed credential efgh seal key abcd"
	now := time.Now().UTC()
	migrationID := uuid.New()
	databaseID := uuid.New()
	migration := &models.DbClusterMigration{
		ID:              migrationID,
		AccountID:       uuid.New(),
		TargetClusterID: uuid.New(),
		Status:          models.DbClusterMigrationStatusFailed,
		Phase:           models.DbClusterMigrationPhaseImporting,
		Error:           rawMigrationError,
		StartedAt:       now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Databases: []models.DbClusterMigrationDatabase{
			{
				MigrationID: migrationID,
				DatabaseID:  databaseID,
				Phase:       models.DbClusterMigrationDBPhaseFailed,
				Error:       rawDatabaseError,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		},
	}

	got := dbClusterMigrationWire(migration)
	require.Equal(t, dbClusterMigrationFailedError, got.Error)
	require.Equal(t, dbClusterMigrationDatabaseFailedError, got.Databases[0].Error)
	require.Equal(t, rawMigrationError, migration.Error)
	require.Equal(t, rawDatabaseError, migration.Databases[0].Error)

	body, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(body), "seal key")
	require.NotContains(t, string(body), "sealed credential")
	require.Contains(t, string(body), models.DbClusterMigrationPhaseImporting)
}
