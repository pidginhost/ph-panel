package account

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// backupDownloadTimeout bounds a single archive stream. It is generous
// on purpose — a multi-hundred-GB tenant can take a long time to dump —
// but finite so a hung agent stream cannot pin a request goroutine and
// its restic subprocess forever. Client disconnect cancels earlier via
// the request context.
const backupDownloadTimeout = 6 * time.Hour

type accountBackupsResponse struct {
	Enabled bool             `json:"enabled"`
	Backups []*models.Backup `json:"backups"`
	Limit   int              `json:"limit"`
	// LastRestore is the tenant's most recent full restore. A restore runs
	// in the background and signs the tenant out while it runs, so this is
	// where they find out how it went.
	LastRestore *models.BackupRestore `json:"last_restore"`
}

func (h *Handler) ListBackups(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	allowed, err := h.backupSelfRestoreAllowed(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_policy_lookup_failed")
		return
	}
	if !allowed {
		httputil.RespondJSON(w, http.StatusOK, accountBackupsResponse{
			Enabled: false,
			Backups: []*models.Backup{},
			Limit:   0,
		})
		return
	}
	if h.backups == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := h.backups.ListByTenant(r.Context(), accountID, limit)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backups_list_failed")
		return
	}
	if rows == nil {
		rows = []*models.Backup{}
	}
	lastRestore, err := h.restores.LatestForTenant(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_restores_lookup_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, accountBackupsResponse{
		Enabled:     true,
		Backups:     rows,
		Limit:       limit,
		LastRestore: lastRestore,
	})
}

// RestoreBackup starts a full restore of the tenant's own snapshot and
// answers 202 once it is recorded. The restore runs as a background job: it
// suspends the account, which signs the tenant out, restores, and resumes
// the account. The outcome is reported as last_restore on the backups list.
func (h *Handler) RestoreBackup(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	allowed, err := h.backupSelfRestoreAllowed(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_policy_lookup_failed")
		return
	}
	if !allowed {
		httputil.RespondError(w, http.StatusForbidden, "backup_self_restore_disabled")
		return
	}
	if h.backups == nil || h.backupSvc == nil || h.jobs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	row, ok := h.restorableBackupFromParam(w, r)
	if !ok {
		return
	}

	req := service.TenantRestoreRequest{CatalogID: row.ID, AutoSuspend: true, AutoResume: true}
	restoreSvc := service.NewTenantRestoreService(h.db, h.backupSvc, h.accountSvc, nil).
		WithStaticSites(h.staticSites.AccountRestored)
	restore, err := restoreSvc.Start(r.Context(), req)
	if err != nil {
		status, code := restoreStartError(err)
		httputil.RespondError(w, status, code)
		return
	}
	// Run updates the row it is given; hand it a copy so the response below
	// does not race the job.
	job := *restore
	if err := h.jobs.Go(r.Context(), "backup_self_restore", service.RestoreJobTimeout, func(ctx context.Context) {
		if _, err := restoreSvc.Run(ctx, &job, req); err != nil {
			slog.WarnContext(ctx, "backup self-restore failed",
				"restore_id", job.ID, "account_id", accountID, "error", err)
		}
	}); err != nil {
		if _, abandonErr := restoreSvc.Abandon(r.Context(), restore, err); abandonErr != nil {
			slog.WarnContext(r.Context(), "backup self-restore abandoned",
				"restore_id", restore.ID, "account_id", accountID, "error", abandonErr)
		}
		httputil.RespondError(w, http.StatusServiceUnavailable, "panel_shutting_down")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "backup_self_restore", row.ID.String(), map[string]string{
		"restore_id": restore.ID.String(),
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]any{"restore": restore})
}

// restoreStartError maps a refused restore to its HTTP answer.
func restoreStartError(err error) (int, string) {
	switch {
	case errors.Is(err, repo.ErrBackupNotFound):
		return http.StatusNotFound, "backup_not_found"
	case errors.Is(err, service.ErrBackupNotRestorable):
		return http.StatusConflict, "backup_not_restorable"
	case errors.Is(err, service.ErrRestoreSnapshotUnreachable):
		return http.StatusConflict, "backup_snapshot_unreachable"
	case errors.Is(err, repo.ErrBackupRestoreInProgress):
		return http.StatusConflict, "restore_in_progress"
	case errors.Is(err, repo.ErrAccountMigrationInProgress):
		return http.StatusConflict, "account_migration_in_progress"
	case errors.Is(err, repo.ErrDbClusterMigrationInProgress):
		return http.StatusConflict, "db_cluster_migration_in_progress"
	case errors.Is(err, service.ErrRestoreRequiresSuspendedAccount):
		return http.StatusConflict, "restore_requires_suspended_account"
	case errors.Is(err, service.ErrZoneDeletionPending):
		return http.StatusConflict, "dns_zone_deletion_pending"
	default:
		return http.StatusInternalServerError, "restore_start_failed"
	}
}

// DownloadBackup streams a successful snapshot back to the tenant as a
// tar archive. It reuses the self-restore plan gate — a tenant allowed
// to restore their own backup is allowed to download it — and mirrors
// RestoreBackup's ownership + status checks before dialing the agent.
// The archive is produced on the agent by StreamBackupArchive
// (restic dump --archive tar) and forwarded chunk-by-chunk; the panel
// never buffers the whole archive.
func (h *Handler) DownloadBackup(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	allowed, err := h.backupSelfRestoreAllowed(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_policy_lookup_failed")
		return
	}
	if !allowed {
		httputil.RespondError(w, http.StatusForbidden, "backup_self_restore_disabled")
		return
	}
	if h.backups == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	row, ok := h.restorableBackupFromParam(w, r)
	if !ok {
		return
	}
	snapshotID := row.ResticSnapshotID

	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}

	// A catalog snapshot belongs to the node whose backup configuration
	// produced it. The account may since have moved to another node, but
	// that does not move or rewrite this catalog entry.
	ctx, cancel := context.WithTimeout(r.Context(), backupDownloadTimeout)
	client, err := h.applyPusher.ProvisioningClient(ctx, row.NodeID)
	if err != nil {
		cancel()
		slog.WarnContext(r.Context(), "backup archive agent dial failed",
			"account_id", accountID, "backup_id", row.ID, "node_id", row.NodeID, "error", err)
		httputil.RespondError(w, http.StatusBadGateway, "agent_dial_failed")
		return
	}
	defer func() {
		cancel()
		_ = client.Close()
	}()

	stream, err := client.Provisioning().StreamBackupArchive(ctx, &agentv1.StreamBackupArchiveRequest{
		TenantId:   accountID.String(),
		SnapshotId: snapshotID,
	})
	if err != nil {
		slog.WarnContext(r.Context(), "backup archive stream open failed",
			"account_id", accountID, "backup_id", row.ID, "node_id", row.NodeID, "error", err)
		httputil.RespondError(w, http.StatusBadGateway, "agent_call_failed")
		return
	}
	reader := &archiveStreamReader{stream: stream}
	// Peek the first non-empty frame so an immediate agent failure
	// (snapshot pruned, backup config missing, or an empty archive)
	// surfaces as a clean 502 before any header is written.
	if err := reader.prime(); err != nil {
		slog.WarnContext(r.Context(), "backup archive stream failed before response",
			"account_id", accountID, "backup_id", row.ID, "node_id", row.NodeID, "error", err)
		httputil.RespondError(w, http.StatusBadGateway, "agent_call_failed")
		return
	}

	// The response is a downloadable tar attachment with an explicit
	// non-HTML Content-Type. The global security middleware adds
	// X-Content-Type-Options: nosniff, and no-store keeps tenant data out
	// of browser and intermediary caches.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
		"filename": backupArchiveFilename(snapshotID),
	}))
	w.WriteHeader(http.StatusOK)

	// Once the 200 response has started there is no in-band way to report
	// an agent or client error without corrupting the tar. Abort the HTTP
	// stream so the browser rejects the download instead of accepting a
	// truncated archive as a successful response. Deferred cleanup still
	// cancels the RPC and its restic subprocess while net/http suppresses
	// the sentinel panic's stack trace.
	if _, err := io.Copy(w, reader); err != nil {
		slog.WarnContext(r.Context(), "backup archive stream interrupted",
			"account_id", accountID, "backup_id", row.ID, "node_id", row.NodeID, "error", err)
		panic(http.ErrAbortHandler)
	}
}

// archiveStreamReader adapts the agent's chunked tar stream to an
// io.Reader so the body can be forwarded with io.Copy. prime() pulls the
// first frame up front so an immediate RPC failure surfaces before the
// response header is committed.
type archiveStreamReader struct {
	stream agentv1.ProvisioningService_StreamBackupArchiveClient
	buf    []byte
	done   bool
}

func (a *archiveStreamReader) prime() error {
	err := a.fill()
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (a *archiveStreamReader) fill() error {
	for len(a.buf) == 0 {
		if a.done {
			return io.EOF
		}
		chunk, err := a.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				a.done = true
			}
			return err
		}
		a.buf = chunk.GetData()
	}
	return nil
}

func (a *archiveStreamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := a.fill(); err != nil {
		return 0, err
	}
	n := copy(p, a.buf)
	a.buf = a.buf[n:]
	return n, nil
}

// restorableBackupFromParam resolves the {id} URL param to the caller's
// own successful, restic-backed backup row, writing the matching error
// and returning ok=false otherwise. Extracting the lookup mirrors
// accountDatabaseFromParam / accountEmailFromParam and keeps the
// request-derived id out of the streaming download handler.
func (h *Handler) restorableBackupFromParam(w http.ResponseWriter, r *http.Request) (*models.Backup, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_catalog_id")
		return nil, false
	}
	row, err := h.backups.FindByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repo.ErrBackupNotFound) {
			httputil.RespondError(w, http.StatusNotFound, "backup_not_found")
			return nil, false
		}
		httputil.RespondError(w, http.StatusInternalServerError, "backup_lookup_failed")
		return nil, false
	}
	if row.TenantID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "backup_not_found")
		return nil, false
	}
	if row.Status != models.BackupStatusSuccess || row.ResticSnapshotID == "" {
		httputil.RespondError(w, http.StatusConflict, "backup_not_restorable")
		return nil, false
	}
	return row, true
}

// backupArchiveFilename builds the attachment filename for a snapshot
// download. The snapshot id is agent-supplied hex (optionally with a
// label); mime.FormatMediaType quotes/encodes anything unusual.
func backupArchiveFilename(snapshotID string) string {
	if snapshotID == "" {
		snapshotID = "snapshot"
	}
	return "backup-" + snapshotID + ".tar"
}

func (h *Handler) backupSelfRestoreAllowed(ctx context.Context, accountID uuid.UUID) (bool, error) {
	account, err := h.accounts.FindByID(ctx, accountID)
	if err != nil || account == nil {
		return false, err
	}
	if account.PlanID == nil {
		return false, nil
	}
	plan, err := h.plans.FindByID(ctx, *account.PlanID)
	if err != nil {
		return false, err
	}
	return models.PlanHasFeature(plan, models.PlanFeatureBackupSelfRestore), nil
}
