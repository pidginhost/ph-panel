package account

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// UninstallApp is the generic app uninstall endpoint. It:
//  1. Validates ownership (installID must belong to accountID + domainID).
//  2. Asks the node how an install still marked installing ended, and stores
//     the answer. While it runs, the uninstall is refused.
//  3. Removes the file tree on the agent (idempotent) from the folder the
//     install went to, but only for an install the node has confirmed as
//     finished and as having written its files. For any other the files stay.
//     When the panel does not know the folder, or another site or app of the
//     account is or may be in it, it answers 409 (app_folder_unknown,
//     app_folder_shared) and removes nothing; keep_files=true then skips
//     this step.
//  4. Drops the database ONLY when DatabaseOwned=true (shared/existing DBs are never touched).
//  5. Removes manifest-provisioned cron jobs via the event-emitting path (so the agent re-renders cron.d).
//  6. Deletes the installed_apps row.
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

	// A row without a job id may belong to an install the node still runs,
	// which would write its files back after the cleanup. It can be
	// uninstalled once the node's limit on an install has passed; the
	// check ends it then, for a customer who never polled its status.
	if row.Status == "installing" && row.AgentJobID == "" {
		if _, err := h.installedApps.EndAbandoned(r.Context(), row.ID); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "install_update_failed")
			return
		}
		row = h.storedInstall(w, r, installID)
		if row == nil {
			return
		}
		if row.Status == "installing" {
			httputil.RespondError(w, http.StatusConflict, "install_in_progress")
			return
		}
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

	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}

	// keep_files=true removes the app from the panel, its own database and
	// cron jobs included, and leaves its files where they are. It is the way
	// out when the panel must not empty the folder: the tenant deletes the
	// files. Anywhere else it would only leave a site without its database.
	keepFiles := r.URL.Query().Get("keep_files") == "true"

	// Nobody may have asked yet how this install ended.
	if row.Status == "installing" {
		if status, code := h.settleInstall(r.Context(), account, row); code != "" {
			httputil.RespondError(w, status, code)
			return
		}
		row = h.storedInstall(w, r, installID)
		if row == nil {
			return
		}
	}

	// Files are deleted only for an install the node has confirmed as finished
	// and as having written them. A failed or unconfirmed one may have written
	// nothing, and its folder may hold a site the panel does not know.
	confirmed := row.Status == "ready" && !row.WroteNothing
	if !confirmed {
		keepFiles = true
	}

	// The uninstall is fail-closed: every agent-side deletion is attempted, but
	// the panel keeps ALL of its control-plane state (install record, owned DB
	// row, cron jobs) unless every agent deletion is confirmed. Deleting the
	// panel record while agent-side files or databases survive would leave an
	// orphan on the node with nothing to reconcile against; retaining the record
	// lets the operator retry the idempotent uninstall until it converges.
	agentDeletionFailed := false

	// --- Step 1: remove the file tree on the agent (idempotent) ---
	var docroot string
	if confirmed {
		// The folder the install went to, as the install sent it. The domain's
		// current root may have changed since, and the parent domain's root is
		// never the target of a subdomain install.
		var sub *models.Subdomain
		if row.SubdomainID != nil {
			sub, err = h.subdomains.FindByID(r.Context(), *row.SubdomainID)
			if err != nil || sub == nil {
				httputil.RespondError(w, http.StatusInternalServerError, "subdomain_lookup_failed")
				return
			}
		}

		// The node's client is made before the folder check opens its
		// transaction, as that needs a pooled connection of its own. An error
		// counts as a failed removal below, after the check had its say.
		var client *agentclient.Client
		var clientErr error
		if !keepFiles {
			client, clientErr = h.applyPusher.ProvisioningClient(r.Context(), *account.NodeID)
			if clientErr == nil {
				defer func() { _ = client.Close() }()
			}
		}
		folder, refusal, nodeErr, err := h.clearInstallFolder(r.Context(), row, sub, keepFiles, func(ctx context.Context, folder string) error {
			if clientErr != nil {
				return clientErr
			}
			resp, err := client.UninstallApp(ctx, &agentv1.UninstallAppRequest{
				TenantId:     accountID.String(),
				DocumentRoot: folder,
				// An install on a path owns its directory. A root install
				// shares the site's, which must stay.
				RemoveRoot: row.InstallPath != "",
			})
			if err != nil {
				return err
			}
			if !resp.GetSuccess() && !resp.GetAlreadyUninstalled() {
				return fmt.Errorf("node reported a failed removal: %s", resp.GetMessage())
			}
			return nil
		})
		if errors.Is(err, errInstallGone) {
			httputil.RespondError(w, http.StatusNotFound, "install_not_found")
			return
		}
		if err != nil {
			slog.Error("app uninstall: folder check failed", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "app_folder_check_failed")
			return
		}
		if keepFiles && refusal == nil {
			httputil.RespondError(w, http.StatusConflict, "app_keep_files_not_needed")
			return
		}
		if !keepFiles && refusal != nil {
			refusal.respond(w)
			return
		}
		if nodeErr != nil {
			slog.Warn("app uninstall: agent file removal failed; retaining record for retry", // #nosec G706 -- slog JSON handler escapes structured values
				"install_id", installID, "slug", row.AppSlug, "error", nodeErr)
			agentDeletionFailed = true
		}
		docroot = folder
	}

	// --- Step 2: drop the database ONLY if this install owns it ---
	// DatabaseOwned=false means shared/use-existing: must never touch that DB.
	// The panel DB row is deleted only after the agent confirms the drop (below),
	// so a failed drop never leaves a live database with no panel record.
	var ownedDBRow *models.Database
	ownedDBLookupFailed := false
	failedDatabase := row.Status == "failed" && row.DatabaseOwned && row.DatabaseID != nil
	if !failedDatabase && row.DatabaseOwned && row.DatabaseID != nil {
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
	if failedDatabase {
		if err := h.releaseInstallDatabase(r.Context(), accountID, *account.NodeID, *row.DatabaseID, row.ID); err != nil {
			slog.Warn("app uninstall: database rollback not confirmed", "install_id", row.ID, "error", err)
			httputil.RespondError(w, http.StatusBadGateway, "uninstall_incomplete_retry")
			return
		}
	}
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

	details := map[string]string{
		"install_id": installID.String(),
		"slug":       row.AppSlug,
		"path":       row.InstallPath,
		"status":     row.Status,
		"keep_files": strconv.FormatBool(keepFiles),
	}
	files := "kept"
	if !keepFiles {
		files = "wiped"
		details["document_root"] = docroot // as sent to the node
	}
	h.audit.Log(r, models.AuditDelete, "app_install", domainID.String(), details)

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "uninstalled", "files": files})
}

// settleInstall asks the node how row's install ended and stores the answer,
// so that the uninstall, and any retry of it after the node forgot the job,
// decides from the stored row. It returns a status and an error code when the
// install still runs or its outcome could not be learned or stored.
func (h *Handler) settleInstall(ctx context.Context, account *models.Account, row *models.InstalledApp) (int, string) {
	nodeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	st, err := h.applyPusher.InstallAppStatus(nodeCtx, *account.NodeID, &agentv1.InstallAppStatusRequest{JobId: row.AgentJobID})
	cancel()
	if err != nil {
		slog.Warn("app uninstall: install state unknown; nothing changed", // #nosec G706 -- slog JSON handler escapes structured values
			"install_id", row.ID, "slug", row.AppSlug, "error", err)
		return http.StatusBadGateway, "app_install_state_unknown"
	}
	switch {
	case st.GetState() == agentv1.InstallJobState_RUNNING:
		return http.StatusConflict, "app_install_in_progress"
	case installSucceeded(row, st):
		code := h.markInstallReady(ctx, account, row, st)
		if code == "install_update_failed" {
			code = "app_install_state_unknown"
		}
		return http.StatusInternalServerError, code
	}
	outcome, wroteNothing := "unconfirmed", false
	if installFailed(row, st) {
		outcome, wroteNothing = "failed", st.GetAlreadyInstalled()
	}
	// When another request stored an outcome first, that one stands: the
	// caller reads the row again and decides from it.
	if _, err := h.installedApps.MarkEnded(ctx, row.ID, outcome, wroteNothing); err != nil {
		slog.Error("app uninstall: install state not stored; nothing removed", // #nosec G706 -- slog JSON handler escapes structured values
			"install_id", row.ID, "slug", row.AppSlug, "error", err)
		return http.StatusInternalServerError, "app_install_state_unknown"
	}
	return 0, ""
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

// The account lock spans the folder check and the removal on the node, so
// both have a limit. The node's is shorter: creates of the account, and
// through the DNS fleet lock those of others, wait while it works.
const (
	appFolderLockLimit = 60 * time.Second
	appRemovalLimit    = 30 * time.Second
)

// folderRefusal says why an uninstall may not empty the install's folder.
type folderRefusal struct {
	status    int // 409 when zero
	code      string
	blockedBy *folderUser // for app_folder_shared, when it is certain
	files     string      // for wordpress_database_in_use: what became of the files, when known
}

func (f *folderRefusal) respond(w http.ResponseWriter) {
	if f.blockedBy == nil {
		httputil.RespondError(w, cmp.Or(f.status, http.StatusConflict), f.code)
		return
	}
	data := map[string]any{"blocked_by": f.blockedBy}
	if f.files != "" {
		data["files"] = f.files
	}
	httputil.RespondErrorData(w, http.StatusConflict, f.code, data)
}

// folderUser is a site or an app of the account and its folder.
type folderUser struct {
	Kind string `json:"kind"` // site, app, or app_unknown_folder; empty when not known
	Name string `json:"name"` // host name, with the path of an app
	App  string `json:"app,omitempty"`
	root string
}

// clearInstallFolder checks the folder of row and, when nothing refuses it
// and the files are not to be kept, has remove empty it on the node.
// Emptying the folder takes everything in it, so nobody else may be there.
// The account lock, which creates and document-root changes take too, is
// held until the node has answered: no site can claim the folder in
// between. The node goes on deleting when the customer leaves the page, so
// the lock does not depend on the request. remove must not use the
// database: another pooled connection could wait for creates that wait for
// this lock.
func (h *Handler) clearInstallFolder(
	ctx context.Context, row *models.InstalledApp, sub *models.Subdomain, keepFiles bool,
	remove func(ctx context.Context, folder string) error,
) (folder string, refusal *folderRefusal, nodeErr, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), appFolderLockLimit)
	defer cancel()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, nil, fmt.Errorf("begin folder check: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, row.AccountID)
	if err != nil || account == nil {
		return "", nil, nil, errors.Join(errors.New("lock account"), err)
	}
	// Another uninstall can finish between the first read and the
	// account lock. Keep the row until the removal ends, so its path
	// cannot be freed and reused while the node deletes files.
	var id uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT id FROM installed_apps
		WHERE id = $1 AND account_id = $2 AND domain_id = $3 FOR UPDATE`,
		row.ID, row.AccountID, row.DomainID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil, errInstallGone
	}
	if err != nil {
		return "", nil, nil, fmt.Errorf("lock install: %w", err)
	}
	folder, refusal, err = uninstallFolder(ctx, tx, account, row, sub, documentRootInUse)
	if err != nil || refusal != nil || keepFiles {
		return "", refusal, nil, err
	}
	nodeCtx, cancelNode := context.WithTimeout(ctx, appRemovalLimit)
	defer cancelNode()
	return folder, nil, remove(nodeCtx, folder), nil
}

var errInstallGone = errors.New("install is gone")

// The caller locks the account and the app or WordPress record first.
// uninstallFolder returns the folder the uninstall of
// row empties on the node, or the refusal: the folder is not known, or
// another site or app is, or may be, in it. sub is the install's subdomain,
// nil for an install on a domain; it may be deleted. inUse reports whether
// the removal would take files of one of the other folders: an app's takes
// everything in the folder, a WordPress's takes less.
func uninstallFolder(
	ctx context.Context, tx *sql.Tx, account *models.Account, row *models.InstalledApp, sub *models.Subdomain,
	inUse func(home, root string, others []string) bool,
) (string, *folderRefusal, error) {
	folder, known := installFolder(row, sub)
	if known {
		_, known = homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(folder))
	}
	if !known {
		return "", &folderRefusal{code: "app_folder_unknown"}, nil
	}
	others, err := otherFolders(ctx, tx, account, row, folder)
	if err != nil {
		return "", nil, err
	}
	for i := range others {
		unknown := others[i].Kind == "app_unknown_folder"
		if !unknown && !inUse(account.HomeDir, domainDocumentRootOrDefault(folder), []string{others[i].root}) {
			continue
		}
		refusal := &folderRefusal{code: "app_folder_shared"}
		// A root outside the home may be anywhere, so it is not named.
		_, placed := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(others[i].root))
		if unknown || (placed && others[i].Kind != "") {
			refusal.blockedBy = &others[i]
		}
		return "", refusal, nil
	}
	return folder, nil, nil
}

// otherFolders lists the account's other live sites and the other apps
// installed on its live domains, WordPress included, with their folders.
// A failed install that wrote nothing has no files. An app whose folder the
// panel does not know may be inside folder, the one of row. Apps of a
// deleted domain are left out like the domain: the customer can neither see
// nor remove them. An app of a deleted subdomain is still listed under its domain, and
// counts.
//
// The site row is installed on is left out when folder is exactly its
// folder, and with it the parked domains that show that site. A site that
// has moved, or that now serves the directory of an install on a path,
// counts like any other.
func otherFolders(ctx context.Context, tx *sql.Tx, account *models.Account, row *models.InstalledApp, folder string) ([]folderUser, error) {
	subRepo := repo.NewSubdomainRepo(tx)
	domains, err := repo.NewDomainRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return nil, fmt.Errorf("list domains: %w", err)
	}
	subs, err := subRepo.ListByAccount(ctx, account.ID)
	if err != nil {
		return nil, fmt.Errorf("list subdomains: %w", err)
	}
	apps, err := repo.NewInstalledAppRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	databases, err := repo.NewDatabaseRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}

	own, _ := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(folder))
	isOwn := func(root string) bool {
		rel, ok := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(root))
		return ok && rel == own
	}
	live := make(map[uuid.UUID]*models.Domain, len(domains))
	ownSite := false
	for i := range domains {
		live[domains[i].ID] = &domains[i]
		if row.SubdomainID == nil && row.InstallPath == "" && domains[i].ID == row.DomainID && isOwn(domains[i].DocumentRoot) {
			ownSite = true
		}
	}
	var others []folderUser
	for i := range subs {
		if row.SubdomainID != nil && subs[i].ID == *row.SubdomainID && isOwn(subs[i].DocumentRoot) {
			ownSite = true
			continue
		}
		name := subs[i].Prefix
		if parent := live[subs[i].DomainID]; parent != nil {
			name += "." + parent.Name
		}
		others = append(others, folderUser{Kind: "site", Name: name, root: subs[i].DocumentRoot})
	}
	for i := range domains {
		if ownSite && isOwn(domains[i].DocumentRoot) &&
			(domains[i].Type == models.DomainTypeParked || (row.SubdomainID == nil && domains[i].ID == row.DomainID)) {
			continue
		}
		others = append(others, folderUser{Kind: "site", Name: domains[i].Name, root: domains[i].DocumentRoot})
	}

	appDatabases := make(map[uuid.UUID]bool, len(apps))
	for i := range apps {
		app := &apps[i]
		if app.DatabaseOwned && app.DatabaseID != nil {
			appDatabases[*app.DatabaseID] = true
		}
		domain := live[app.DomainID]
		if app.ID == row.ID || domain == nil || (app.WroteNothing && app.Status == "failed") {
			continue
		}
		user := folderUser{Kind: "app", Name: domain.Name + app.InstallPath, App: app.AppSlug}
		var sub *models.Subdomain
		if app.SubdomainID != nil {
			if sub, err = subRepo.FindByID(ctx, *app.SubdomainID); err != nil {
				return nil, fmt.Errorf("load subdomain of an app: %w", err)
			}
			if sub == nil {
				return nil, errors.New("subdomain of an app is gone")
			}
			user.Name = sub.Prefix + "." + domain.Name
		}
		root, known := installFolder(app, sub)
		if !known {
			user.Kind = "app_unknown_folder"
		}
		user.root = root
		others = append(others, user)
	}

	// WordPress has no installed_apps row: a database linked to a domain
	// stands for the install at that path. When row is a WordPress, its own
	// database is left out.
	for i := range databases {
		db := &databases[i]
		if db.DomainID == nil || appDatabases[db.ID] || live[*db.DomainID] == nil ||
			(row.DatabaseOwned && row.DatabaseID != nil && db.ID == *row.DatabaseID) || withoutFiles(db) {
			continue
		}
		domain := live[*db.DomainID]
		if db.InstallPath != "" && !strings.HasPrefix(db.InstallPath, "/") {
			// The database of an app install on a subdomain has its folder.
			others = append(others, folderUser{root: db.InstallPath})
			continue
		}
		if strings.HasPrefix(db.Name, "wp_") {
			user := folderUser{Kind: "app", Name: domain.Name + db.InstallPath, App: "wordpress"}
			if db.DocumentRoot == nil {
				user.Kind = "app_unknown_folder"
			} else {
				user.root = *db.DocumentRoot
			}
			others = append(others, user)
			continue
		}
		// An imported subdomain can have an absolute folder. Its database
		// key also looks like a URL path, so check both interpretations.
		if _, ok := homeRelativeDocumentRoot(account.HomeDir, db.InstallPath); ok {
			others = append(others, folderUser{root: db.InstallPath})
		}
		// An unlinked database has no recorded site root. Check the
		// current root and the one in use when row was installed.
		others = append(others, folderUser{root: domainDocumentRootOrDefault(domain.DocumentRoot) + db.InstallPath})
		if domain.ID == row.DomainID && row.SubdomainID == nil {
			// A path install records the full folder; database paths are
			// relative to the site's root, even after a move.
			root := strings.TrimSuffix(domainDocumentRootOrDefault(folder), row.InstallPath)
			others = append(others, folderUser{root: root + db.InstallPath})
		}
	}
	return others, nil
}
