package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// backupConfigResponse is what the admin SPA receives. Credential
// fields are redacted to booleans so a snooping operator session
// can't read them off the wire — operators rotate by re-pasting
// the secret, never by reading the existing value.
type backupConfigResponse struct {
	NodeID               uuid.UUID `json:"node_id"`
	Enabled              bool      `json:"enabled"`
	S3Endpoint           string    `json:"s3_endpoint"`
	S3Bucket             string    `json:"s3_bucket"`
	S3Region             string    `json:"s3_region"`
	RepoURL              string    `json:"repo_url"`
	S3AccessKeySet       bool      `json:"s3_access_key_set"`
	S3SecretKeySet       bool      `json:"s3_secret_key_set"`
	PassphraseSet        bool      `json:"passphrase_set"`
	RetentionDailyDays   int       `json:"retention_daily_days"`
	RetentionWeeklyDays  int       `json:"retention_weekly_days"`
	RetentionMonthlyDays int       `json:"retention_monthly_days"`
}

// backupConfigPayload is the inbound shape for PUT. Empty
// credential fields preserve the stored ciphertext (matches
// repo.Upsert semantics) so a re-save without re-typing keys
// keeps working.
type backupConfigPayload struct {
	Enabled              bool   `json:"enabled"`
	S3Endpoint           string `json:"s3_endpoint"`
	S3Bucket             string `json:"s3_bucket"`
	S3Region             string `json:"s3_region"`
	RepoURL              string `json:"repo_url"`
	S3AccessKey          string `json:"s3_access_key"`
	S3SecretKey          string `json:"s3_secret_key"`
	RepoPassphrase       string `json:"repo_passphrase"`
	RetentionDailyDays   int    `json:"retention_daily_days"`
	RetentionWeeklyDays  int    `json:"retention_weekly_days"`
	RetentionMonthlyDays int    `json:"retention_monthly_days"`
}

type restoreBackupPayload struct {
	AutoSuspend bool `json:"auto_suspend"`
	AutoResume  bool `json:"auto_resume"`
}

// GetNodeBackupConfig returns the panel-stored backup config for
// a node. Returns an empty redacted response (not 404) when no
// config has been saved yet so the SPA renders the empty form
// without an error toast.
func (h *Handler) GetNodeBackupConfig(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	if h.backupConfigs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	cfg, err := h.backupConfigs.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, repo.ErrBackupConfigNotFound) {
			httputil.RespondJSON(w, http.StatusOK, backupConfigResponse{
				NodeID:               id,
				RetentionDailyDays:   repo.DefaultBackupRetentionDailyDays,
				RetentionWeeklyDays:  repo.DefaultBackupRetentionWeeklyDays,
				RetentionMonthlyDays: repo.DefaultBackupRetentionMonthlyDays,
			})
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "load_failed: "+err.Error())
		return
	}
	httputil.RespondJSON(w, http.StatusOK, redactBackupConfig(cfg))
}

// PutNodeBackupConfig upserts the per-node backup config and pushes
// the new effective settings to the agent before returning success.
// That keeps the admin UI from claiming a node was configured when
// the agent rejected or never received the settings.
func (h *Handler) PutNodeBackupConfig(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	if h.backupConfigs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dial_disabled")
		return
	}
	if !h.ensureFreshBackupNode(w, r, id) {
		return
	}
	var p backupConfigPayload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	cfg := &models.BackupConfig{
		NodeID:               id,
		Enabled:              p.Enabled,
		S3Endpoint:           p.S3Endpoint,
		S3Bucket:             p.S3Bucket,
		S3Region:             p.S3Region,
		RepoURL:              p.RepoURL,
		S3AccessKey:          p.S3AccessKey,
		S3SecretKey:          p.S3SecretKey,
		RepoPassphrase:       p.RepoPassphrase,
		RetentionDailyDays:   p.RetentionDailyDays,
		RetentionWeeklyDays:  p.RetentionWeeklyDays,
		RetentionMonthlyDays: p.RetentionMonthlyDays,
	}
	if err := h.backupConfigs.Upsert(r.Context(), cfg); err != nil {
		if errors.Is(err, repo.ErrBackupRepoHasSnapshots) {
			httputil.RespondError(w, http.StatusConflict, "backup_repo_has_snapshots")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "save_failed: "+err.Error())
		return
	}
	effective, err := h.backupConfigs.Get(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "load_saved_config_failed: "+err.Error())
		return
	}
	if err := h.pushBackupConfig(r.Context(), id, effective); err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "push_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "backup_config", id.String(), map[string]string{
		"enabled":   strconv.FormatBool(effective.Enabled),
		"s3_bucket": effective.S3Bucket,
	})

	httputil.RespondJSON(w, http.StatusOK, redactBackupConfig(effective))
}

// InitNodeBackupRepo proxies to the agent's InitRepo RPC. Useful
// as a "test connection" button on first save — the agent
// reports success/failure synchronously and the SPA surfaces it.
func (h *Handler) InitNodeBackupRepo(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dial_disabled")
		return
	}
	if !h.ensureFreshBackupNode(w, r, id) {
		return
	}
	// Like snapshot listing, init can wait on remote repository storage.
	ctx, cancel := context.WithTimeout(r.Context(), service.RestoreJobTimeout)
	defer cancel()
	res, err := h.applyPusher.InitBackupRepo(ctx, id)
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "init_repo: "+err.Error())
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"success":             res.Success,
		"already_initialised": res.AlreadyInitialised,
		"message":             res.Message,
	})
}

// ListBackups returns the fleet-wide backup catalog. Filterable
// by node_id or account_id. Pagination via ?limit= (default 100,
// max 1000).
func (h *Handler) ListBackups(w http.ResponseWriter, r *http.Request) {
	if h.backups == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}

	var (
		rows []*models.Backup
		err  error
	)
	switch {
	case q.Get("account_id") != "":
		id, parseErr := uuid.Parse(q.Get("account_id"))
		if parseErr != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
			return
		}
		rows, err = h.backups.ListByTenant(r.Context(), id, limit)
	case q.Get("node_id") != "":
		id, parseErr := uuid.Parse(q.Get("node_id"))
		if parseErr != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
			return
		}
		rows, err = h.backups.ListByNode(r.Context(), id, limit)
	default:
		rows, err = h.backups.List(r.Context(), limit)
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "list_failed: "+err.Error())
		return
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	restores, err := repo.NewBackupRestoreRepo(h.db).LatestForBackups(r.Context(), ids)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_restores_lookup_failed")
		return
	}
	type catalogEntry struct {
		*models.Backup
		LastRestore *models.BackupRestore `json:"last_restore,omitempty"`
	}
	out := make([]catalogEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, catalogEntry{Backup: row, LastRestore: restores[row.ID]})
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// ListBackupEvents returns recent node_events rows scoped to backup
// resources. The backups page uses this for per-catalog progress
// without needing the operator to open the full fleet events page.
func (h *Handler) ListBackupEvents(w http.ResponseWriter, r *http.Request) {
	if h.nodeEvents == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "events_not_configured")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	filter := repo.EventFilter{
		ResourceType: "backup",
		ResourceID:   q.Get("backup_id"),
		Limit:        limit,
	}
	events, total, err := h.nodeEvents.ListFiltered(r.Context(), filter)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "events_list_failed")
		return
	}
	if events == nil {
		events = []models.NodeEvent{}
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"events": events,
		"total":  total,
		"limit":  limit,
	})
}

// RunBackupNow fires the scheduler's BackupNow off-band so the
// operator can trigger a snapshot pass without tying the fleet walk
// to the browser/proxy request lifetime.
func (h *Handler) RunBackupNow(w http.ResponseWriter, r *http.Request) {
	if h.backupSched == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backup_scheduler_disabled")
		return
	}
	if !h.backupSched.BackupNowAsync(h.backgroundCtx()) {
		httputil.RespondError(w, http.StatusConflict, "backup_tick_already_running")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "backup_run_now", "fleet", map[string]string{
		"queued": strconv.FormatBool(true),
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

// RestoreBackup starts a full restore of a catalog snapshot on behalf of an
// admin and answers 202 once it is recorded; the restore runs as a
// background job. By default the tenant must already be suspended; callers
// may opt into panel-managed suspend and resume. Progress and the outcome
// show on the backups page through its last_restore catalog field.
func (h *Handler) RestoreBackup(w http.ResponseWriter, r *http.Request) {
	if h.backupSvc == nil || h.jobs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backup_service_disabled")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_catalog_id")
		return
	}
	var payload restoreBackupPayload
	if err := decodeOptionalJSON(r, &payload); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	req := service.TenantRestoreRequest{CatalogID: id, AutoSuspend: payload.AutoSuspend, AutoResume: payload.AutoResume}
	restoreSvc := service.NewTenantRestoreService(h.db, h.backupSvc, h.accountSvc, nil).
		WithStaticSites(h.staticSites.AccountRestored)
	restore, err := restoreSvc.Start(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrZoneDeletionPending):
			httputil.RespondErrorDetail(w, http.StatusConflict, "dns_zone_deletion_pending", err.Error())
		case errors.Is(err, repo.ErrBackupNotFound):
			httputil.RespondError(w, http.StatusNotFound, "backup_not_found")
		case errors.Is(err, service.ErrRestoreRequiresSuspendedAccount):
			httputil.RespondError(w, http.StatusConflict, err.Error())
		case errors.Is(err, service.ErrBackupNotRestorable):
			httputil.RespondError(w, http.StatusConflict, "backup_not_restorable")
		case errors.Is(err, service.ErrRestoreSnapshotUnreachable):
			httputil.RespondError(w, http.StatusConflict, "backup_snapshot_unreachable: "+err.Error())
		case errors.Is(err, repo.ErrBackupRestoreInProgress):
			httputil.RespondError(w, http.StatusConflict, "restore_in_progress")
		case errors.Is(err, repo.ErrAccountMigrationInProgress):
			httputil.RespondError(w, http.StatusConflict, "account_migration_in_progress")
		case errors.Is(err, repo.ErrDbClusterMigrationInProgress):
			httputil.RespondError(w, http.StatusConflict, "db_cluster_migration_in_progress")
		default:
			httputil.RespondError(w, http.StatusBadGateway, "restore_preflight_failed: "+err.Error())
		}
		return
	}
	// Run updates the row it is given; hand it a copy so the response below
	// does not race the job.
	job := *restore
	if err := h.jobs.Go(r.Context(), "backup_restore", service.RestoreJobTimeout, func(ctx context.Context) {
		if _, err := restoreSvc.Run(ctx, &job, req); err != nil {
			slog.WarnContext(ctx, "backup restore failed",
				"restore_id", job.ID, "catalog_id", id, "error", err)
		}
	}); err != nil {
		if _, abandonErr := restoreSvc.Abandon(r.Context(), restore, err); abandonErr != nil {
			slog.WarnContext(r.Context(), "backup restore abandoned",
				"restore_id", restore.ID, "catalog_id", id, "error", abandonErr)
		}
		httputil.RespondError(w, http.StatusServiceUnavailable, "panel_shutting_down")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "backup_restore", id.String(), map[string]string{
		"restore_id":   restore.ID.String(),
		"auto_suspend": strconv.FormatBool(payload.AutoSuspend),
		"auto_resume":  strconv.FormatBool(payload.AutoResume),
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]any{"restore": restore})
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(r.Body).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// ForgetBackup forgets the snapshot on the agent and drops the
// catalog row.
func (h *Handler) ForgetBackup(w http.ResponseWriter, r *http.Request) {
	if h.backupSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backup_service_disabled")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_catalog_id")
		return
	}
	if err := h.backupSvc.Forget(r.Context(), id); err != nil {
		if errors.Is(err, service.ErrBackupRepositoryBusy) {
			httputil.RespondError(w, http.StatusConflict, "backup_repository_busy")
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "forget_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditDelete, "backup", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (h *Handler) ensureFreshBackupNode(w http.ResponseWriter, r *http.Request, nodeID uuid.UUID) bool {
	fresh, err := h.nodeHealth.IsFresh(r.Context(), nodeID, h.config.HeartbeatStaleAfter)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node health lookup failed")
		return false
	}
	if !fresh {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.config.HeartbeatStaleAfter.Seconds())))
		httputil.RespondError(w, http.StatusServiceUnavailable, "target node is offline")
		return false
	}
	return true
}

func (h *Handler) pushBackupConfig(ctx context.Context, nodeID uuid.UUID, cfg *models.BackupConfig) error {
	ctx, cancel := context.WithTimeout(ctx, service.DefaultRetryPolicy().PerCallTimeout)
	defer cancel()
	res, err := h.applyPusher.SetBackupConfig(ctx, nodeID, &agentv1.SetBackupConfigRequest{
		Enabled:        cfg.Enabled,
		S3Endpoint:     cfg.S3Endpoint,
		S3Bucket:       cfg.S3Bucket,
		S3Region:       cfg.S3Region,
		S3AccessKey:    cfg.S3AccessKey,
		S3SecretKey:    cfg.S3SecretKey,
		RepoUrl:        cfg.RepoURL,
		RepoPassphrase: cfg.RepoPassphrase,
	})
	if err != nil {
		return err
	}
	if res != nil && !res.Success {
		return errors.New(res.Message)
	}
	return nil
}

func redactBackupConfig(c *models.BackupConfig) backupConfigResponse {
	if c == nil {
		return backupConfigResponse{}
	}
	return backupConfigResponse{
		NodeID:               c.NodeID,
		Enabled:              c.Enabled,
		S3Endpoint:           c.S3Endpoint,
		S3Bucket:             c.S3Bucket,
		S3Region:             c.S3Region,
		RepoURL:              c.RepoURL,
		S3AccessKeySet:       c.S3AccessKey != "",
		S3SecretKeySet:       c.S3SecretKey != "",
		PassphraseSet:        c.RepoPassphrase != "",
		RetentionDailyDays:   c.RetentionDailyDays,
		RetentionWeeklyDays:  c.RetentionWeeklyDays,
		RetentionMonthlyDays: c.RetentionMonthlyDays,
	}
}
