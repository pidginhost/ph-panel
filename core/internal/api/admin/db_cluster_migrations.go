package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/dbclusterhealth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// dbClusterMigrationPatroniTimeout bounds each live leader-resolution probe.
const dbClusterMigrationPatroniTimeout = 3 * time.Second

type migrateToClusterRequest struct {
	TargetClusterID uuid.UUID `json:"target_cluster_id"`
}

const (
	dbClusterMigrationFailedError         = "db_cluster_migration_failed"
	dbClusterMigrationNotFoundError       = "db_cluster_migration_not_found"
	dbClusterMigrationDatabaseFailedError = "db_cluster_migration_database_failed"
	dbClusterMigrationInProgressError     = "db_cluster_migration_in_progress"
)

// MigrateAccountToCluster accepts a move of an account's PostgreSQL
// databases onto a Patroni cluster and answers 202 once the migration row is
// claimed. The move runs as a background job; the data plane dials the
// source node and the cluster leader via the agent RPCs. GET
// /db-cluster-migrations/{id} follows it.
func (h *Handler) MigrateAccountToCluster(w http.ResponseWriter, r *http.Request) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "migration_not_configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	var req migrateToClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.TargetClusterID == uuid.Nil {
		httputil.RespondError(w, http.StatusBadRequest, "missing_target_cluster_id")
		return
	}
	if h.jobs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "migration_not_configured")
		return
	}

	dataPlane := service.NewDbClusterMigrationDataPlane(
		h.applyPusher,
		h.dbClusters,
		dbclusterhealth.NewPatroniClient(dbClusterMigrationPatroniTimeout),
		nil,
	)
	migrationSvc := service.NewDbClusterMigrationService(h.db, h.accountSvc, dataPlane, dataPlane, dataPlane, dataPlane, dataPlane, nil)
	migration, err := migrationSvc.Start(r.Context(), service.DbClusterMigrationInput{
		AccountID:       id,
		TargetClusterID: req.TargetClusterID,
	})
	if err != nil {
		status, code := dbClusterMigrationPostError(err)
		httputil.RespondError(w, status, code)
		return
	}

	// Run updates the row it is given; hand it a copy so the response below
	// does not race the job.
	job := *migration
	if err := h.jobs.Go(r.Context(), "db_cluster_migration", service.AccountMigrationJobTimeout, func(ctx context.Context) {
		if _, err := migrationSvc.Run(ctx, &job); err != nil {
			slog.WarnContext(ctx, "db cluster migration failed",
				"migration_id", job.ID, "account_id", id, "error", err)
		}
	}); err != nil {
		if _, abandonErr := migrationSvc.Abandon(r.Context(), migration, err); abandonErr != nil {
			slog.WarnContext(r.Context(), "db cluster migration abandoned",
				"migration_id", migration.ID, "account_id", id, "error", abandonErr)
		}
		httputil.RespondError(w, http.StatusServiceUnavailable, "panel_shutting_down")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "db_cluster_migration", migration.ID.String(), map[string]string{
		"account_id":        id.String(),
		"target_cluster_id": req.TargetClusterID.String(),
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]any{"migration": dbClusterMigrationWire(migration)})
}

// ListDbClusterMigrations returns the migration history, most recent first.
func (h *Handler) ListDbClusterMigrations(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	rows, total, err := repo.NewDbClusterMigrationRepo(h.db).List(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_migrations_list_failed")
		return
	}
	httputil.RespondList(w, dbClusterMigrationsWire(rows), pg.Page, pg.PerPage, total)
}

// GetDbClusterMigration returns one migration with its per-database progress.
func (h *Handler) GetDbClusterMigration(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_migration_id")
		return
	}
	migration, err := repo.NewDbClusterMigrationRepo(h.db).FindByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repo.ErrDbClusterMigrationNotFound) {
			httputil.RespondError(w, http.StatusNotFound, "db_cluster_migration_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_migration_get_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{"migration": dbClusterMigrationWire(migration)})
}

func dbClusterMigrationsWire(rows []models.DbClusterMigration) []models.DbClusterMigration {
	out := make([]models.DbClusterMigration, 0, len(rows))
	for i := range rows {
		out = append(out, *dbClusterMigrationWire(&rows[i]))
	}
	return out
}

func dbClusterMigrationPostError(err error) (int, string) {
	switch {
	case errors.Is(err, service.ErrDbClusterMigrationNotFound):
		return http.StatusNotFound, dbClusterMigrationNotFoundError
	case errors.Is(err, repo.ErrDbClusterMigrationInProgress):
		return http.StatusConflict, dbClusterMigrationInProgressError
	case errors.Is(err, repo.ErrAccountMigrationInProgress):
		return http.StatusConflict, "account_migration_in_progress"
	case errors.Is(err, repo.ErrBackupRestoreInProgress):
		return http.StatusConflict, "restore_in_progress"
	default:
		return http.StatusConflict, dbClusterMigrationFailedError
	}
}

func dbClusterMigrationWire(m *models.DbClusterMigration) *models.DbClusterMigration {
	if m == nil {
		return nil
	}
	out := *m
	if out.Error != "" {
		out.Error = dbClusterMigrationFailedError
	}
	if len(m.Databases) > 0 {
		out.Databases = make([]models.DbClusterMigrationDatabase, len(m.Databases))
		copy(out.Databases, m.Databases)
		for i := range out.Databases {
			if out.Databases[i].Error != "" {
				out.Databases[i].Error = dbClusterMigrationDatabaseFailedError
			}
		}
	}
	return &out
}
