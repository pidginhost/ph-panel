package account

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// UninstallApp is the generic app uninstall endpoint. It:
//  1. Validates ownership (installID must belong to accountID + domainID).
//  2. Removes the file tree on the agent (idempotent) from the folder the
//     install went to. When the panel does not know that folder it answers
//     409 app_folder_unknown and changes nothing; keep_files=true skips this
//     step.
//  3. Drops the database ONLY when DatabaseOwned=true (shared/existing DBs are never touched).
//  4. Removes manifest-provisioned cron jobs via the event-emitting path (so the agent re-renders cron.d).
//  5. Deletes the installed_apps row.
//
// @Summary Uninstall an app
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param installID path string true "Install ID"
// @Param keep_files query bool false "Leave the app's files in place; the record, its own database and its cron jobs are still removed"
// @Success 200 {string} string
// @Failure 409 {string} string "app_folder_unknown: the folder of the install is not known; nothing was changed"
// @Router /account/domains/{domainID}/apps/installs/{installID} [delete]
func (h *Handler) UninstallApp(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())

	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	installID, err := uuid.Parse(chi.URLParam(r, "installID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_install_id")
		return
	}

	// Load the install record.
	row, err := h.installedApps.FindByID(r.Context(), installID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
		return
	}
	// Ownership guard: 404 on missing, cross-account, or cross-domain (no leaking of existence).
	if row == nil || row.AccountID != accountID || row.DomainID != domainID {
		httputil.RespondError(w, http.StatusNotFound, "install_not_found")
		return
	}

	// Load the account to get the node id for agent calls.
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "account_has_no_node")
		return
	}

	// keep_files=true removes the app from the panel, its own database and
	// cron jobs included, and leaves its files where they are. It is the way
	// out for an install whose folder the panel does not know: the tenant
	// deletes the files, and the panel never guesses a folder to empty.
	keepFiles := r.URL.Query().Get("keep_files") == "true"

	// The folder the install went to, as the install sent it. The domain's
	// current root may have changed since, and the parent domain's root is
	// never the target of a subdomain install.
	var docroot string
	if !keepFiles {
		var sub *models.Subdomain
		if row.SubdomainID != nil {
			s, serr := h.subdomains.FindByID(r.Context(), *row.SubdomainID)
			if serr != nil || s == nil {
				httputil.RespondError(w, http.StatusInternalServerError, "subdomain_lookup_failed")
				return
			}
			sub = s
		}
		folder, known := installFolder(row, sub)
		if !known {
			httputil.RespondError(w, http.StatusConflict, "app_folder_unknown")
			return
		}
		docroot = folder
	}

	// removeRoot=true when the install owns its own directory (sub-path install).
	// A root install shares the domain's docroot so we must not remove it.
	removeRoot := row.InstallPath != ""

	// The uninstall is fail-closed: every agent-side deletion is attempted, but
	// the panel keeps ALL of its control-plane state (install record, owned DB
	// row, cron jobs) unless every agent deletion is confirmed. Deleting the
	// panel record while agent-side files or databases survive would leave an
	// orphan on the node with nothing to reconcile against; retaining the record
	// lets the operator retry the idempotent uninstall until it converges.
	agentDeletionFailed := false

	// --- Step 1: remove the file tree on the agent (idempotent) ---
	if !keepFiles {
		uninstallCtx, cancelUninstall := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancelUninstall()
		uninstallResp, uerr := h.applyPusher.UninstallApp(uninstallCtx, *account.NodeID, &agentv1.UninstallAppRequest{
			TenantId:     accountID.String(),
			DocumentRoot: docroot,
			RemoveRoot:   removeRoot,
		})
		if uerr != nil {
			slog.Warn("app uninstall: agent file removal failed; retaining record for retry", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "slug", row.AppSlug, "error", uerr)
			agentDeletionFailed = true
		} else if uninstallResp == nil || (!uninstallResp.GetSuccess() && !uninstallResp.GetAlreadyUninstalled()) {
			slog.Warn("app uninstall: agent reported file removal failure; retaining record for retry", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "slug", row.AppSlug, "message", uninstallResp.GetMessage())
			agentDeletionFailed = true
		}
	}

	// --- Step 2: drop the database ONLY if this install owns it ---
	// DatabaseOwned=false means shared/use-existing: must never touch that DB.
	// The panel DB row is deleted only after the agent confirms the drop (below),
	// so a failed drop never leaves a live database with no panel record.
	var ownedDBRow *models.Database
	ownedDBLookupFailed := false
	if row.DatabaseOwned && row.DatabaseID != nil {
		dbRow, lerr := h.databases.FindByID(r.Context(), *row.DatabaseID)
		if lerr != nil {
			slog.Error("app uninstall: owned database lookup failed; retaining record for retry", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "db_id", *row.DatabaseID, "error", lerr)
			ownedDBLookupFailed = true
		} else if dbRow == nil {
			slog.Error("app uninstall: owned database record missing; retaining install record", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "db_id", *row.DatabaseID)
			ownedDBLookupFailed = true
		} else {
			dbReq := &agentv1.ChangeRequest{
				TenantId: accountID.String(),
				Type:     agentv1.ChangeType_DELETE,
				Change: &agentv1.ChangeRequest_Database{Database: &agentv1.Database{
					Name:     dbRow.Name,
					Engine:   dbRow.Engine,
					Username: dbRow.Username,
				}},
			}
			dbCtx, cancelDB := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancelDB()
			dbResult, derr := h.applyPusher.PushWithRetry(dbCtx, *account.NodeID, dbReq, service.DefaultRetryPolicy())
			if derr == nil && dbResult != nil && dbResult.GetSuccess() {
				ownedDBRow = dbRow
			} else {
				// ApplyChange DELETE reports Success=false when the desired-state
				// database is already absent. This occurs after a prior agent delete
				// succeeded but later panel cleanup failed. Confirm absence through
				// the typed GetResource contract so an operator retry can converge
				// without relying on the agent's error-message text.
				verifyCtx, cancelVerify := context.WithTimeout(r.Context(), 10*time.Second)
				_, databaseVerifyErr := h.applyPusher.GetResource(
					verifyCtx, *account.NodeID, accountID.String(), "database", dbRow.Name,
				)
				databaseAbsent := status.Code(databaseVerifyErr) == codes.NotFound
				var tenantVerifyErr error
				tenantExists := false
				if databaseAbsent {
					// GetResource uses NotFound for both a missing resource and a
					// missing tenant. Only the former confirms that this database
					// deletion converged; a missing tenant could mask an orphan.
					tenantResp, terr := h.applyPusher.GetResource(
						verifyCtx, *account.NodeID, accountID.String(), "tenant", accountID.String(),
					)
					tenantVerifyErr = terr
					tenantExists = terr == nil && tenantResp != nil && tenantResp.GetTenant() != nil
				}
				cancelVerify()
				if databaseAbsent && tenantExists {
					ownedDBRow = dbRow
					slog.Info("app uninstall: agent database already absent; continuing panel cleanup", // #nosec G706 -- slog JSON handler escapes structured values
						"install_id", installID, "db_name", dbRow.Name)
				} else {
					slog.Warn("app uninstall: agent db delete not confirmed; retaining record for retry", // #nosec G706 -- slog JSON handler escapes structured values
						"install_id", installID, "db_name", dbRow.Name, "delete_error", derr,
						"delete_message", dbResult.GetMessage(), "database_verify_error", databaseVerifyErr,
						"tenant_verify_error", tenantVerifyErr, "tenant_exists", tenantExists)
					agentDeletionFailed = true
				}
			}
		}
	}

	// Fail closed: if any agent-side deletion failed, retain every panel record
	// (install, owned DB, crons) so a retry can converge. Nothing is deleted.
	if agentDeletionFailed {
		httputil.RespondError(w, http.StatusBadGateway, "uninstall_incomplete_retry")
		return
	}
	if ownedDBLookupFailed {
		httputil.RespondError(w, http.StatusInternalServerError, "owned_database_lookup_failed")
		return
	}

	// Load linked cron jobs before changing any panel-side state. If this lookup
	// fails, deleting the install would detach still-active cron jobs through the
	// ON DELETE SET NULL foreign key and make a retry unable to find them.
	crons, cerr := h.cronJobs.ListByInstalledApp(r.Context(), row.ID)
	if cerr != nil {
		slog.Error("app uninstall: cron lookup failed; retaining panel records", // #nosec G706 -- slog JSON handler escapes structured values
			"install_id", installID, "error", cerr)
		httputil.RespondError(w, http.StatusInternalServerError, "cron_lookup_failed")
		return
	}

	// All agent-side deletions confirmed. Remove the owned DB's panel row now
	// that the agent has dropped it.
	if ownedDBRow != nil {
		if derr := h.databases.Delete(r.Context(), ownedDBRow.ID); derr != nil {
			slog.Error("app uninstall: panel db row delete failed; retaining install record", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "db_id", ownedDBRow.ID, "error", derr)
			httputil.RespondError(w, http.StatusInternalServerError, "database_record_delete_failed")
			return
		}
	}

	// --- Step 3: remove manifest-provisioned cron jobs via the event-emitting path ---
	// Deleting the row alone does NOT re-render the agent's cron.d; we must emit
	// EventCronJobDeleted so the event dispatcher pushes the removal to the agent.
	for _, cron := range crons {
		if derr := h.cronJobs.Delete(r.Context(), cron.ID); derr != nil {
			slog.Error("app uninstall: cron row delete failed; retaining install record", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "cron_id", cron.ID, "error", derr)
			httputil.RespondError(w, http.StatusInternalServerError, "cron_delete_failed")
			return
		}
		h.events.Emit(r.Context(), service.Event{
			Type:      service.EventCronJobDeleted,
			AccountID: accountID,
			CronJob:   cron,
		})
	}

	// --- Step 4: delete the install record ---
	if derr := h.installedApps.Delete(r.Context(), row.ID); derr != nil {
		slog.Error("app uninstall: install record delete failed", // #nosec G706 -- slog JSON handler escapes structured values
			"install_id", installID, "error", derr)
		httputil.RespondError(w, http.StatusInternalServerError, "install_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "app_install", domainID.String(), map[string]string{
		"install_id": installID.String(),
		"slug":       row.AppSlug,
		"path":       row.InstallPath,
		"keep_files": strconv.FormatBool(keepFiles),
	})

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "uninstalled"})
}

// installFolder returns the folder row's install was sent to and whether
// the panel is certain of it. sub is the install's subdomain, nil for an
// install on a domain. A subdomain's folder never changes, so it stands in
// for a subdomain row without a recorded folder; a recorded folder that
// disagrees with it, or an empty one, which the node reads as its default
// folder, is not certain.
func installFolder(row *models.InstalledApp, sub *models.Subdomain) (string, bool) {
	if sub == nil {
		if row.DocumentRoot == nil {
			return "", false
		}
		return *row.DocumentRoot, true
	}
	if sub.DocumentRoot == "" || (row.DocumentRoot != nil && *row.DocumentRoot != sub.DocumentRoot) {
		return "", false
	}
	return sub.DocumentRoot, true
}
