package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"path"
	"regexp"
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
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// installWordPressRequest is what the SPA submits. The DB
// credentials are not exposed — the panel auto-generates them so
// the tenant never has to think about it.
type installWordPressRequest struct {
	// Path is the optional sub-path under the domain's docroot.
	// Empty / "/" means "install at the domain root". Anything else
	// must look like "/blog" or "/shop/store" — alphanumeric
	// segments separated by single slashes, no traversal.
	Path          string `json:"path"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}

type installWordPressResponse struct {
	Success          bool   `json:"success"`
	AlreadyInstalled bool   `json:"already_installed"`
	Path             string `json:"path"`
	LoginURL         string `json:"login_url"`
	SiteURL          string `json:"site_url"`
	DBName           string `json:"db_name"`
	DBUser           string `json:"db_user"`
	Message          string `json:"message"`
}

// pathSegmentRe matches a single URL/FS path segment we'll accept
// for sub-installs. Must start with a lowercase letter or digit,
// then alnum / "._-". Conservative on purpose — keeps the FS path
// safe for shell quoting and the URL clean.
var pathSegmentRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// probeHTTPS opens a short-lived TLS dial to <domain>:443 through dial
// and reports whether the handshake completed. Cert validity is
// intentionally not enforced — staging Let's Encrypt certs
// (X1/E1 staging roots), self-signed pairs the operator dropped
// in by hand, and ACME-pending intermediates all count as "https
// works" for the purpose of picking a WP siteurl scheme. The dial
// uses InsecureSkipVerify because the only signal we want is "is
// something serving TLS on 443"; the operator's browser will do
// real cert verification when they hit the URL afterwards.
func probeHTTPS(ctx context.Context, dial netguard.DialFunc, domain string) bool {
	if domain == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := dial(ctx, "tcp", net.JoinHostPort(domain, "443"))
	if err != nil {
		return false
	}
	conn := tls.Client(raw, &tls.Config{
		InsecureSkipVerify: true, // #nosec G402 -- presence-probe, not auth; browsers do real verification
		ServerName:         domain,
		MinVersion:         tls.VersionTLS12,
	})
	defer conn.Close() //nolint:errcheck
	return conn.HandshakeContext(ctx) == nil
}

// httpsProbeDial is the dial probeHTTPS uses for an account. The tenant
// controls the domain's DNS, so the target is vetted like a webhook's: a
// public address that is neither the panel host nor a fleet node. The one
// exception is own, the addresses of the node hosting the account, which is
// what the probe is asking about and is reachable whatever its class, so a
// fleet on a private network still gets https installs.
func httpsProbeDial(opts netguard.Options, fleet netguard.DenyFunc, own ...netip.Addr) netguard.DialFunc {
	opts.Deny = fleet
	opts.Allow = own
	return netguard.New(opts).DialContext(false)
}

// probeAccountHTTPS is probeHTTPS for a domain of account.
func (h *Handler) probeAccountHTTPS(ctx context.Context, account *models.Account, domain string) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var own []netip.Addr
	if account.NodeID != nil {
		node, err := h.nodes.FindByID(ctx, *account.NodeID)
		if err != nil || node == nil {
			return false
		}
		own, err = h.fleet.NodeAddresses(ctx, *node)
		if err != nil {
			return false
		}
	}
	return probeHTTPS(ctx, httpsProbeDial(netguard.Options{}, h.fleet.Deny, own...), domain)
}

// normalizeInstallPath validates and canonicalises the SPA's path
// input. Returns ("", nil) for "domain root" and ("/blog", nil) for
// a sub-path. Any leading/trailing slashes are trimmed for
// validation, then a single leading slash is reapplied.
func normalizeInstallPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "", nil
	}
	// path.Clean resolves "..", "//", trailing slashes — the result
	// must equal the input we'd build by hand or the user smuggled
	// traversal in.
	cleaned := path.Clean("/" + strings.TrimPrefix(p, "/"))
	if cleaned == "/" {
		return "", nil
	}
	for _, seg := range strings.Split(strings.TrimPrefix(cleaned, "/"), "/") {
		if !pathSegmentRe.MatchString(seg) {
			return "", fmt.Errorf("invalid path segment %q", seg)
		}
	}
	return cleaned, nil
}

// InstallWordPress provisions a database for the domain and drives
// the agent's AppInstallerService to lay down a fresh WordPress
// install. Tenant-only endpoint; the URL ties an install to a
// specific domain owned by the caller.
//
// Synchronous: the handler waits for both the DB ApplyChange and
// the InstallWordPress RPC to complete. ~5-15s in practice — the
// SPA shows a spinner; client timeouts should be at least 30s.
func (h *Handler) InstallWordPress(w http.ResponseWriter, r *http.Request) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req installWordPressRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	req.Title = strings.TrimSpace(req.Title)
	req.AdminUser = strings.TrimSpace(req.AdminUser)
	req.AdminEmail = strings.TrimSpace(req.AdminEmail)
	req.AdminPassword = strings.TrimSpace(req.AdminPassword)

	installPath, err := normalizeInstallPath(req.Path)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_path")
		return
	}

	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "title", req.Title)
	httputil.ValidateRequired(errs, "admin_user", req.AdminUser)
	httputil.ValidateRequired(errs, "admin_email", req.AdminEmail)
	httputil.ValidateRequired(errs, "admin_password", req.AdminPassword)
	if req.AdminEmail != "" {
		if _, err := mail.ParseAddress(req.AdminEmail); err != nil {
			errs["admin_email"] = "must be a valid email"
		}
	}
	if len(req.AdminPassword) < 8 {
		errs["admin_password"] = "must be at least 8 characters"
	}
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}

	// Reject duplicates at the same (domain_id, install_path) so a
	// retry with the same path doesn't spawn a second DB row.
	existing, _ := h.databases.ListByDomain(r.Context(), domainID)
	for _, d := range existing {
		if d.InstallPath == installPath {
			httputil.RespondError(w, http.StatusConflict, "install_already_exists_at_path")
			return
		}
	}

	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusConflict, "account_not_placed_on_node")
		return
	}
	// Build the Tenant CREATE for step 0 before anything is persisted, so
	// a failed read refuses the install without leaving a database row.
	user, err := h.users.FindByID(r.Context(), account.UserID)
	if err != nil || user == nil || user.Username == "" {
		httputil.RespondError(w, http.StatusInternalServerError, "user_lookup_failed")
		return
	}
	tenantCreate, err := h.tenants.TenantCreateRequest(r.Context(), accountID, account, user.Username, domain)
	if err != nil {
		slog.Error("wp install: tenant state load failed", "account_id", accountID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "tenant_state_load_failed")
		return
	}

	// Generate per-install DB credentials. We use base32-without-
	// padding for the random parts: friendly to MySQL identifier
	// rules (no special chars), uppercase, fixed length, ~95 bits
	// of entropy in 19 chars. Username/dbname are 16 chars to fit
	// MySQL's identifier limits with a "wp_" prefix.
	dbName, err := dbIdent("wp_", 13)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_name_generation_failed")
		return
	}
	dbUser, err := dbIdent("wp_", 13)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_user_generation_failed")
		return
	}
	dbPass, err := randomPassword(24)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_pass_generation_failed")
		return
	}

	// Persist the panel-side database row first so the orphan
	// scanner doesn't flag the agent's database as orphaned. The
	// engine string mirrors what the agent's DB provisioner expects.
	// The row keeps the folder exactly as the node is sent it below: the
	// domain's root can change later, the install stays where it is. The agent
	// resolves a relative docroot against the tenant's home dir.
	docRoot := wordpressDocumentRoot(domain, installPath)
	dbRow := &models.Database{
		AccountID:    accountID,
		DomainID:     &domainID,
		InstallPath:  installPath,
		DocumentRoot: &docRoot,
		Name:         dbName,
		Engine:       "mariadb",
		Username:     dbUser,
	}
	if err := h.limits.AddDatabase(r.Context(), dbRow); err != nil {
		if respondLimitError(w, err) {
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "db_record_create_failed")
		return
	}

	// What becomes of the files, recorded however the install ends: an
	// uninstall deletes only files this install wrote. It stays empty while
	// the node has the install and has not answered.
	filesState := models.DatabaseFilesFailed
	defer func() {
		if filesState == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if err := h.databases.SetFilesState(ctx, dbRow.ID, filesState); err != nil {
			slog.Error("wp install: recording the result failed", "db_id", dbRow.ID, "files_state", filesState, "error", err)
		}
	}()

	// Step 0: ensure the tenant actually exists on the agent. The
	// agent rejects Database CREATE for an unknown tenant. Two
	// scenarios where we'd get here without prior provisioning:
	//   (a) the account was created with node_id=NULL (operator
	//       didn't pick a node in the form) and a node was assigned
	//       later — AgentPushHooks.onAccountCreated didn't fire a
	//       Tenant CREATE because the original create had no node.
	//   (b) the agent state was wiped (manual cleanup, redeploy)
	//       but the panel kept its records.
	// In both cases the right action is "push the current account
	// state to the agent as a CREATE." If the tenant already exists
	// on the agent the CREATE is rejected as duplicate, which we
	// swallow — the WP install only needs the tenant present.
	tenantCtx, tenantCancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer tenantCancel()
	tenantResult, tenantErr := h.applyPusher.PushWithRetry(tenantCtx, *account.NodeID, tenantCreate, service.DefaultRetryPolicy())
	if tenantErr == nil && tenantResult != nil && !tenantResult.Success {
		// "duplicate" is the only Success=false path we tolerate;
		// any other rejection should bubble up. The agent's
		// applyTenantCreate returns "tenant <id> already exists",
		// so substring-match on "exists" is robust enough.
		if !strings.Contains(strings.ToLower(tenantResult.Message), "exists") {
			slog.Error("wp install: tenant create rejected", "account_id", accountID, "agent_message", tenantResult.Message)
			httputil.RespondError(w, http.StatusBadGateway, "tenant_provision_rejected: "+tenantResult.Message)
			return
		}
	} else if tenantErr != nil {
		slog.Error("wp install: tenant create failed", "account_id", accountID, "error", tenantErr)
		httputil.RespondError(w, http.StatusBadGateway, "tenant_provision_failed")
		return
	}

	// Step 1: synchronously push the database CREATE to the agent.
	// Using PushWithRetry directly (not via AgentPushHooks) gives us
	// the synchronous semantics InstallWordPress needs — the WP
	// install must run *after* the DB exists.
	dbCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	dbReq := &agentv1.ChangeRequest{
		TenantId: accountID.String(),
		Type:     agentv1.ChangeType_CREATE,
		Change: &agentv1.ChangeRequest_Database{Database: &agentv1.Database{
			Name:     dbName,
			Engine:   "mariadb",
			Username: dbUser,
			Password: dbPass,
		}},
	}
	dbResult, err := h.applyPusher.PushWithRetry(dbCtx, *account.NodeID, dbReq, service.DefaultRetryPolicy())
	if err != nil {
		slog.Error("wp install: db push failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusBadGateway, "db_provision_failed")
		return
	}
	if dbResult != nil && !dbResult.Success {
		slog.Error("wp install: db push rejected", "account_id", accountID, "agent_message", dbResult.Message)
		httputil.RespondError(w, http.StatusBadGateway, "db_provision_rejected")
		return
	}

	// Compute the site_url (the URL that lands in WP_HOME / WP_SITEURL).
	// scheme picks https only when the domain actually answers on
	// port 443. SSLEnabled alone is a panel-side intent flag — agent
	// nginx may still be serving plain http while ACME is mid-flight
	// (or never started, when ssl.acme.email is empty). Baking
	// https://<domain> into wp-options before a 443 listener exists
	// leaves wp-login.php redirecting to a port that times out.
	// Probe with a short connect timeout, ignore cert validity (LE
	// staging / self-signed are still "https works"), use http when
	// anything goes wrong. Falls back to SSLEnabled for callers
	// behind a reverse proxy that hides 443 from the panel host.
	scheme := "http"
	if domain.SSLEnabled && h.probeAccountHTTPS(r.Context(), account, domain.Name) {
		scheme = "https"
	}
	siteURL := scheme + "://" + domain.Name + installPath

	// WordPress uses MariaDB credentials. Keep wp-config on localhost until
	// the MariaDB cluster path supports remote tenant-app connections; only
	// PostgreSQL tenant configs can use an HA VIP.
	dbHost := h.tenantDBHost(r.Context(), account, dbRow.Engine)

	// Step 2: install WordPress on the tenant's docroot.
	installCtx, cancelInstall := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancelInstall()
	installReq := &agentv1.InstallWordPressRequest{
		TenantId:      accountID.String(),
		Domain:        domain.Name,
		DocumentRoot:  docRoot,
		SiteUrl:       siteURL,
		DbName:        dbName,
		DbUser:        dbUser,
		DbPassword:    dbPass,
		DbHost:        dbHost,
		SiteTitle:     req.Title,
		AdminUser:     req.AdminUser,
		AdminEmail:    req.AdminEmail,
		AdminPassword: req.AdminPassword,
	}
	filesState = ""
	installResult, err := h.applyPusher.InstallWordPress(installCtx, *account.NodeID, installReq)
	if err != nil {
		slog.Error("wp install: agent rpc failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_install_failed")
		return
	}
	filesState = models.DatabaseFilesWritten
	if installResult.GetAlreadyInstalled() {
		filesState = models.DatabaseFilesNone
	}
	if !installResult.GetSuccess() {
		filesState = models.DatabaseFilesFailed
		slog.Error("wp install: agent reported failure", "account_id", accountID, "domain", domain.Name, "message", installResult.GetMessage()) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_install_failed_on_agent: "+installResult.GetMessage())
		return
	}

	h.audit.Log(r, models.AuditCreate, "wordpress_install", domain.ID.String(), map[string]string{
		"domain":  domain.Name,
		"path":    installPath,
		"db_name": dbName,
	})

	loginURL := installResult.GetLoginUrl()
	if scheme == "https" && strings.HasPrefix(loginURL, "http://") {
		loginURL = "https://" + strings.TrimPrefix(loginURL, "http://")
	}
	httputil.RespondJSON(w, http.StatusOK, installWordPressResponse{
		Success:          true,
		AlreadyInstalled: installResult.GetAlreadyInstalled(),
		Path:             installPath,
		LoginURL:         loginURL,
		SiteURL:          siteURL,
		DBName:           dbName,
		DBUser:           dbUser,
		Message:          installResult.GetMessage(),
	})
}

type uninstallWordPressRequest struct {
	// Path matches the install_path the SPA displayed in
	// WordPressStatus. "" or "/" target the root install.
	Path string `json:"path"`
}

type updateWordPressRequest struct {
	Path string `json:"path"`
}

type updateWordPressResponse struct {
	Success          bool   `json:"success"`
	Path             string `json:"path"`
	BackupID         string `json:"backup_id"`
	BackupSnapshotID string `json:"backup_snapshot_id"`
	Message          string `json:"message"`
}

func (h *Handler) UpdateWordPress(w http.ResponseWriter, r *http.Request) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}
	if h.backupSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	var req updateWordPressRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
			return
		}
	}
	installPath, err := normalizeInstallPath(req.Path)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_path")
		return
	}

	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusConflict, "account_not_placed_on_node")
		return
	}

	dbs, _ := h.databases.ListByDomain(r.Context(), domainID)
	dbRow := databaseAtPath(dbs, installPath)
	if dbRow == nil {
		httputil.RespondError(w, http.StatusNotFound, "wordpress_install_not_found")
		return
	}
	apps, err := h.appsByDatabase(r.Context(), domainID)
	if err != nil {
		slog.Error("wp update: installed apps lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
		return
	}

	backupCtx, cancelBackup := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancelBackup()
	backup, err := h.backupSvc.RunBackupForAccount(backupCtx, accountID, models.BackupRetentionDaily)
	if err != nil {
		slog.Error("wp update: pre-update backup failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
		httputil.RespondError(w, http.StatusConflict, "wordpress_update_backup_failed")
		return
	}

	updateCtx, cancelUpdate := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancelUpdate()
	updateResult, err := h.applyPusher.UpdateWordPress(updateCtx, *account.NodeID, &agentv1.UpdateWordPressRequest{
		TenantId:     accountID.String(),
		DocumentRoot: wordpressFolderInUse(domain, dbRow, apps[dbRow.ID]),
	})
	if err != nil {
		slog.Error("wp update: agent rpc failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_update_failed")
		return
	}
	if !updateResult.GetSuccess() {
		slog.Error("wp update: agent reported failure", "account_id", accountID, "domain", domain.Name, "message", updateResult.GetMessage()) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_update_failed_on_agent: "+updateResult.GetMessage())
		return
	}

	h.audit.Log(r, models.AuditUpdate, "wordpress_install", domain.ID.String(), map[string]string{
		"domain":    domain.Name,
		"path":      installPath,
		"backup_id": backup.ID.String(),
	})
	httputil.RespondJSON(w, http.StatusOK, updateWordPressResponse{
		Success:          true,
		Path:             installPath,
		BackupID:         backup.ID.String(),
		BackupSnapshotID: backup.ResticSnapshotID,
		Message:          updateResult.GetMessage(),
	})
}

// UninstallWordPress removes the WordPress of the (domain, install_path)
// pair the caller names: its files on the node, then its database.
//
// The node is sent the folder the install went to, not the domain's current
// root, which may have changed since, and only when the wp-config.php there
// names the install's database: an earlier or later WordPress in the folder
// is not this install's. The database is dropped when the node confirms the
// removal, now or on an earlier try, or when the install failed or wrote
// nothing; the files in the folder then stay. Any other WordPress that is
// not found keeps its database. Every refusal leaves files, database and record as
// they are.
//
// @Summary Uninstall WordPress
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param keep_files query bool false "Leave all files in place and remove only the database and the record. For a WordPress the panel can remove itself it is accepted only after app_folder_unknown, app_folder_shared or wordpress_files_not_found"
// @Success 200 {object} httputil.JSONResponse "files is kept when the panel left every file in place: always for an install that failed or found a WordPress already there"
// @Failure 409 {string} string "No file and no database was deleted. app_folder_unknown: the folder of the install is not known; app_folder_shared: the removal would, or may, take files of another site or app, and data.blocked_by names the first one; wordpress_files_not_found: the node found no WordPress with the database of this install in the folder; app_install_in_progress: the install may still be running; wordpress_managed_as_app: the install belongs to the list of installed apps; app_keep_files_not_needed: keep_files=true without one of the first three"
// @Failure 502 {string} string "The node did not confirm the removal; the record is kept for a retry. app_install_state_unknown: the panel has no answer to the install and the node could not be asked, so nothing was changed"
// @Router /account/domains/{domainID}/install/wordpress [delete]
func (h *Handler) UninstallWordPress(w http.ResponseWriter, r *http.Request) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req uninstallWordPressRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
			return
		}
	}
	installPath, err := normalizeInstallPath(req.Path)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_path")
		return
	}
	keepFiles := r.URL.Query().Get("keep_files") == "true"

	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusConflict, "account_not_placed_on_node")
		return
	}

	// A failed read must not look like a WordPress without a record.
	dbs, err := h.databases.ListByDomain(r.Context(), domainID)
	if err != nil {
		slog.Error("wp uninstall: database lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "database_lookup_failed")
		return
	}
	dbRow := databaseAtPath(dbs, installPath)
	if dbRow == nil && keepFiles {
		httputil.RespondError(w, http.StatusNotFound, "wordpress_install_not_found")
		return
	}
	if dbRow != nil {
		apps, err := h.appsByDatabase(r.Context(), domainID)
		if err != nil {
			slog.Error("wp uninstall: installed apps lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
			httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
			return
		}
		if apps[dbRow.ID] != nil {
			httputil.RespondError(w, http.StatusConflict, "wordpress_managed_as_app")
			return
		}
	}

	if dbRow != nil && dbRow.FilesState == nil && time.Since(dbRow.CreatedAt) < wordPressInstallLimit {
		httputil.RespondError(w, http.StatusConflict, "app_install_in_progress")
		return
	}

	// The install as the folder check knows it. Without a record, the
	// WordPress can only be in the domain's current folder; a deleted domain
	// has none.
	install := &models.InstalledApp{AccountID: accountID, DomainID: domainID, InstallPath: installPath}
	if dbRow != nil {
		install.DocumentRoot, install.DatabaseID, install.DatabaseOwned = dbRow.DocumentRoot, &dbRow.ID, true
	} else if domain.Status != models.DomainStatusDeleted {
		folder := wordpressDocumentRoot(domain, installPath)
		install.DocumentRoot = &folder
	}

	// The work finishes even when the client goes away: a removal whose answer
	// is lost cannot be told from a site that is missing.
	ctx := context.WithoutCancel(r.Context())

	// The node's client is made before the folder check opens its
	// transaction. An error counts as a failed call below, after the check
	// had its say.
	client, clientErr := h.applyPusher.FilesClient(ctx, *account.NodeID)
	if clientErr == nil {
		defer func() { _ = client.Close() }()
	}
	// ownFiles reports whether the WordPress in folder is the one of dbRow.
	ownFiles := func(ctx context.Context, folder string) (bool, error) {
		if clientErr != nil {
			return false, clientErr
		}
		return wordPressUsesDatabase(ctx, client, account, folder, dbRow.Name)
	}
	removalSent := false
	nodeFailed := func(err error) {
		slog.Error("wp uninstall: agent rpc failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		if dbRow != nil && dbRow.FilesState == nil && !removalSent {
			httputil.RespondError(w, http.StatusBadGateway, "app_install_state_unknown")
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_uninstall_failed")
	}

	// Files are deleted only for an install the node finished. One that
	// failed or wrote nothing leaves its database and record to remove, and so
	// does one whose files an earlier uninstall removed, unless they are back.
	entryOnly := dbRow != nil && entryOnlyInstall(dbRow)
	if dbRow != nil && !entryOnly && withoutFiles(dbRow) && dbRow.DocumentRoot != nil {
		own, err := ownFiles(ctx, *dbRow.DocumentRoot)
		if err != nil {
			nodeFailed(err)
			return
		}
		entryOnly = !own
	}

	var docRoot string
	var result *agentv1.UninstallWordPressResponse
	if !entryOnly {
		folder, refusal, nodeErr, err := h.clearInstallFolder(ctx, install, nil, keepFiles, wordPressFolderShared,
			func(ctx context.Context, folder string) error {
				// The node removes any WordPress it finds in the folder.
				if dbRow != nil {
					own, err := ownFiles(ctx, folder)
					if err != nil {
						return err
					}
					if !own {
						return errNotThisWordPress
					}
				}
				if clientErr != nil {
					return clientErr
				}
				removalSent = true
				var err error
				result, err = client.UninstallWordPress(ctx, &agentv1.UninstallWordPressRequest{
					TenantId:     accountID.String(),
					DocumentRoot: folder,
					// A sub-path install owns its directory. A root install shares
					// the site's with other content, so the directory stays.
					RemoveRoot: installPath != "",
				})
				return err
			})
		if err != nil {
			slog.Error("wp uninstall: folder check failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
			httputil.RespondError(w, http.StatusInternalServerError, "app_folder_check_failed")
			return
		}
		switch {
		case keepFiles && refusal == nil:
			own, err := ownFiles(ctx, *dbRow.DocumentRoot)
			if err != nil {
				nodeFailed(err)
				return
			}
			if own {
				httputil.RespondError(w, http.StatusConflict, "app_keep_files_not_needed")
				return
			}
		case keepFiles:
		case refusal != nil:
			refusal.respond(w)
			return
		case errors.Is(nodeErr, errNotThisWordPress), nodeErr == nil && dbRow != nil && result.GetAlreadyUninstalled():
			httputil.RespondError(w, http.StatusConflict, "wordpress_files_not_found")
			return
		case nodeErr != nil:
			nodeFailed(nodeErr)
			return
		case !result.GetSuccess():
			slog.Error("wp uninstall: agent reported failure", "account_id", accountID, "domain", domain.Name, "message", result.GetMessage()) // #nosec G706 -- slog JSON handler escapes structured values
			httputil.RespondError(w, http.StatusBadGateway, "wordpress_uninstall_failed_on_agent: "+result.GetMessage())
			return
		case dbRow != nil:
			// Without the mark a retry asks the customer before it drops the
			// database, so the uninstall can go on.
			if err := h.databases.SetFilesState(ctx, dbRow.ID, models.DatabaseFilesRemoved); err != nil {
				slog.Error("wp uninstall: recording the node's answer failed", "db_id", dbRow.ID, "error", err)
			}
		}
		docRoot = folder
	}

	if dbRow != nil {
		// The row stays until the node confirms the drop, so a retry can
		// finish the uninstall.
		if err := h.dropWordPressDatabase(ctx, *account.NodeID, dbRow); err != nil {
			slog.Warn("wp uninstall: agent db delete not confirmed; retaining record for retry", "account_id", accountID, "db_name", dbRow.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
			httputil.RespondError(w, http.StatusBadGateway, "uninstall_incomplete_retry")
			return
		}
		if err := h.databases.Delete(ctx, dbRow.ID); err != nil {
			slog.Error("wp uninstall: panel db row delete failed", "account_id", accountID, "db_id", dbRow.ID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
			httputil.RespondError(w, http.StatusInternalServerError, "database_record_delete_failed")
			return
		}
	}

	details := map[string]string{
		"domain":     domain.Name,
		"path":       installPath,
		"keep_files": strconv.FormatBool(keepFiles),
	}
	if entryOnly {
		details["files_state"] = *dbRow.FilesState // no file was this install's
	} else if !keepFiles {
		details["document_root"] = docRoot // as sent to the node
	}
	h.audit.Log(r, models.AuditDelete, "wordpress_install", domain.ID.String(), details)

	files := "wiped"
	if keepFiles || (dbRow != nil && entryOnlyInstall(dbRow)) {
		files = "kept"
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"success":             true,
		"files":               files,
		"already_uninstalled": entryOnly || result.GetAlreadyUninstalled(),
		"path":                installPath,
		"message":             result.GetMessage(),
	})
}

// wordPressFolderShared reports whether removing the WordPress in folder
// would take files of one of the others with it. The node removes
// WordPress's own files from the folder and the three directories below, and
// the folder itself only when nothing is left in it, so a site in any other
// directory inside the folder is safe. A folder that cannot be placed inside
// the home counts as shared.
func wordPressFolderShared(home, folder string, others []string) bool {
	root, ok := homeRelativeDocumentRoot(home, domainDocumentRootOrDefault(folder))
	if !ok {
		return true
	}
	for _, other := range others {
		rel, ok := homeRelativeDocumentRoot(home, domainDocumentRootOrDefault(other))
		if !ok || rel == root {
			return true
		}
		for _, dir := range []string{"wp-admin", "wp-content", "wp-includes"} {
			if rel == root+"/"+dir || strings.HasPrefix(rel, root+"/"+dir+"/") {
				return true
			}
		}
	}
	return false
}

// wordPressInstallLimit is longer than an install can take, its calls to the
// node included. Younger installs without a recorded end may still run.
const wordPressInstallLimit = 10 * time.Minute

// errNotThisWordPress stops an uninstall whose folder has no WordPress, or
// one that uses another database.
var errNotThisWordPress = errors.New("the folder does not hold this WordPress")

// withoutFiles reports whether the install of db is known to have no files.
// After a failed install some may be left.
func withoutFiles(db *models.Database) bool {
	return db.FilesState != nil && (*db.FilesState == models.DatabaseFilesNone || *db.FilesState == models.DatabaseFilesRemoved)
}

// entryOnlyInstall reports whether the node said that the install of db did
// not end with files of its own.
func entryOnlyInstall(db *models.Database) bool {
	return db.FilesState != nil && (*db.FilesState == models.DatabaseFilesNone || *db.FilesState == models.DatabaseFilesFailed)
}

// wordPressUsesDatabase reports whether the wp-config.php in docRoot names
// the database. The panel makes up that name for one install and sends it
// only to the node, which writes it there, so it tells this install from an
// earlier or later WordPress in the same folder. A config that cannot be
// read proves nothing and counts as another one; an error means that the
// node could not be asked.
func wordPressUsesDatabase(ctx context.Context, client *service.FilesClient, account *models.Account, docRoot, database string) (bool, error) {
	rel, ok := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(docRoot))
	if !ok {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stream, err := client.Files().Read(ctx, &agentv1.FileReadRequest{TenantId: account.ID.String(), Path: rel + "/wp-config.php"})
	var config []byte
	for err == nil && len(config) < 1<<20 {
		var chunk *agentv1.FileChunk
		chunk, err = stream.Recv()
		config = append(config, chunk.GetData()...)
	}
	if err == nil || errors.Is(err, io.EOF) {
		return bytes.Contains(config, []byte(database)), nil
	}
	// The file service reports a missing file without a typed code.
	if code := status.Code(err); code == codes.Unknown || code == codes.NotFound {
		return false, nil
	}
	return false, fmt.Errorf("read wp-config.php: %w", err)
}

// dropWordPressDatabase drops the database on the node and returns nil only
// when it is gone. The node rejects the delete of a database it does not
// have, which is what a retry meets after an earlier drop, so its absence is
// then confirmed by a read; a missing tenant answers that read the same way
// and proves nothing.
func (h *Handler) dropWordPressDatabase(ctx context.Context, nodeID uuid.UUID, db *models.Database) error {
	tenantID := db.AccountID.String()
	dropCtx, cancelDrop := context.WithTimeout(ctx, 30*time.Second)
	defer cancelDrop()
	result, err := h.applyPusher.PushWithRetry(dropCtx, nodeID, &agentv1.ChangeRequest{
		TenantId: tenantID,
		Type:     agentv1.ChangeType_DELETE,
		Change:   &agentv1.ChangeRequest_Database{Database: &agentv1.Database{Name: db.Name}},
	}, service.DefaultRetryPolicy())
	if err == nil && result.GetSuccess() {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("node rejected the delete: %s", result.GetMessage())
	}
	verifyCtx, cancelVerify := context.WithTimeout(ctx, 10*time.Second)
	defer cancelVerify()
	if _, verr := h.applyPusher.GetResource(verifyCtx, nodeID, tenantID, "database", db.Name); status.Code(verr) != codes.NotFound {
		return err
	}
	tenant, terr := h.applyPusher.GetResource(verifyCtx, nodeID, tenantID, "tenant", tenantID)
	if terr != nil || tenant.GetTenant() == nil {
		return err
	}
	return nil
}

// databaseAtPath returns the record of the install at installPath, or nil.
func databaseAtPath(dbs []models.Database, installPath string) *models.Database {
	for i := range dbs {
		if dbs[i].InstallPath == installPath {
			return &dbs[i]
		}
	}
	return nil
}

// appsByDatabase returns the installed apps of a domain by their database.
// Their databases rows carry an install path like those of WordPress, but
// the app list manages them.
func (h *Handler) appsByDatabase(ctx context.Context, domainID uuid.UUID) (map[uuid.UUID]*models.InstalledApp, error) {
	apps, err := h.installedApps.ListByDomain(ctx, domainID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*models.InstalledApp, len(apps))
	for i := range apps {
		if apps[i].DatabaseID != nil {
			out[*apps[i].DatabaseID] = &apps[i]
		}
	}
	return out, nil
}

// wordpressFolderInUse returns the folder status and update look in: the one
// recorded for the install, so that they act on the WordPress uninstall
// would remove, or the domain's current one when none is recorded. Neither
// deletes anything, so that guess is safe there. app is the installed app
// that owns the database, if any.
func wordpressFolderInUse(domain *models.Domain, db *models.Database, app *models.InstalledApp) string {
	recorded := db.DocumentRoot
	if app != nil && app.DatabaseOwned {
		recorded = app.DocumentRoot
	}
	if recorded != nil {
		return *recorded
	}
	return wordpressDocumentRoot(domain, db.InstallPath)
}

// wordPressConfigFound asks the file service for wp-config.php. The service
// takes paths relative to the tenant home, while a stored docroot may be the
// absolute path on the node.
func wordPressConfigFound(ctx context.Context, client *service.FilesClient, account *models.Account, docRoot string) bool {
	rel, ok := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(docRoot))
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := client.Files().Stat(ctx, &agentv1.StatRequest{TenantId: account.ID.String(), Path: rel + "/wp-config.php"})
	return err == nil
}

// installEntry mirrors one row of the SPA's "installed apps" list.
// The panel returns one per (domain_id, install_path) so the SPA
// can render multi-install domains without inventing a sentinel
// path for "the root install".
type installEntry struct {
	Path           string               `json:"path"`
	SiteURL        string               `json:"site_url"`
	LoginURL       string               `json:"login_url"`
	DBName         string               `json:"db_name"`
	DBUser         string               `json:"db_user"`
	Installed      bool                 `json:"installed"`
	Plugins        []wordPressExtension `json:"plugins,omitempty"`
	Themes         []wordPressExtension `json:"themes,omitempty"`
	InventoryError string               `json:"inventory_error,omitempty"`
	// SSLPending is true when the operator toggled ssl_enabled on
	// the domain but the agent hasn't reported back a non-null
	// ssl_expires_at yet — cert is in flight. The SPA surfaces a
	// "cert pending" badge alongside the https link so a 502 on
	// click is explainable instead of confusing.
	SSLPending bool `json:"ssl_pending"`
	// ManagedAsApp is true for an install made from the app list. It is
	// uninstalled there; UninstallWordPress refuses it.
	ManagedAsApp bool `json:"managed_as_app,omitempty"`
	// Status is "failed" for an install that did not finish, and
	// WroteNothing is true for one that found a WordPress already there.
	// Their uninstall deletes only the database and the entry.
	Status       string `json:"status,omitempty"`
	WroteNothing bool   `json:"wrote_nothing,omitempty"`
}

type wordPressExtension struct {
	Name            string `json:"name"`
	Title           string `json:"title"`
	Version         string `json:"version"`
	Status          string `json:"status"`
	UpdateAvailable bool   `json:"update_available"`
	UpdateVersion   string `json:"update_version"`
}

// WordPressStatus reports every WordPress install present on the
// domain. The SPA hits this on page load to decide between "show
// install form" vs "show post-install state with links" — and to
// list multiple sub-path installs side-by-side. Detection is the
// intersection of (panel DB row exists) and (wp-config.php exists
// on disk under the install's docroot): both are required so a
// half-rolled-back install doesn't keep showing as "installed".
//
// @Router /account/domains/{domainID}/install/wordpress [get]
func (h *Handler) WordPressStatus(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	// Honor operator intent: when ssl_enabled is toggled on, render
	// https URLs. The probeHTTPS hack the install handler uses to
	// gate wp-options writes is wrong here — silently downgrading
	// the displayed URL to http hides the operator's choice and
	// makes "I enabled SSL but it shows http" look like a bug.
	// Cert-not-yet-issued state is surfaced separately via
	// ssl_pending so the SPA can show a "cert provisioning" badge
	// without lying about the URL.
	scheme := "http"
	if domain.SSLEnabled {
		scheme = "https"
	}
	sslPending := domain.SSLEnabled && (domain.SSLExpiresAt == nil || domain.SSLExpiresAt.IsZero())

	resp := map[string]any{
		"installed":   false,
		"site_url":    scheme + "://" + domain.Name,
		"installs":    []installEntry{},
		"can_install": true,
	}

	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil || account.NodeID == nil {
		httputil.RespondJSON(w, http.StatusOK, resp)
		return
	}

	dbs, _ := h.databases.ListByDomain(r.Context(), domainID)
	if len(dbs) == 0 {
		httputil.RespondJSON(w, http.StatusOK, resp)
		return
	}

	var fileClient *service.FilesClient
	if h.applyPusher != nil {
		if c, derr := h.applyPusher.FilesClient(r.Context(), *account.NodeID); derr == nil {
			fileClient = c
			defer func() { _ = c.Close() }()
		}
	}

	apps, err := h.appsByDatabase(r.Context(), domainID)
	if err != nil {
		slog.Error("wp status: installed apps lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
		return
	}

	entries := make([]installEntry, 0, len(dbs))
	rootInstalled := false
	for _, d := range dbs {
		path := d.InstallPath
		app := apps[d.ID]
		docRoot := wordpressFolderInUse(domain, &d, app)
		installed := fileClient != nil && wordPressConfigFound(r.Context(), fileClient, account, docRoot)
		entry := installEntry{
			Path:         path,
			SiteURL:      scheme + "://" + domain.Name + path,
			LoginURL:     scheme + "://" + domain.Name + path + "/wp-login.php",
			DBName:       d.Name,
			DBUser:       d.Username,
			Installed:    installed,
			SSLPending:   sslPending,
			ManagedAsApp: app != nil,
		}
		if app == nil && d.FilesState != nil {
			entry.WroteNothing = *d.FilesState == models.DatabaseFilesNone
			if *d.FilesState == models.DatabaseFilesFailed {
				entry.Status = "failed"
			}
		}
		if installed && h.applyPusher != nil && account.NodeID != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			inventory, ierr := h.applyPusher.WordPressInventory(ctx, *account.NodeID, &agentv1.WordPressInventoryRequest{
				TenantId:     accountID.String(),
				DocumentRoot: docRoot,
			})
			cancel()
			if ierr != nil {
				entry.InventoryError = ierr.Error()
			} else if inventory != nil && !inventory.GetSuccess() {
				entry.InventoryError = inventory.GetMessage()
			} else if inventory != nil {
				entry.Plugins = wordPressExtensionsFromProto(inventory.GetPlugins())
				entry.Themes = wordPressExtensionsFromProto(inventory.GetThemes())
			}
		}
		entries = append(entries, entry)
		if path == "" && installed {
			rootInstalled = true
		}
	}

	resp["installs"] = entries
	resp["installed"] = rootInstalled
	if rootInstalled {
		resp["login_url"] = scheme + "://" + domain.Name + "/wp-login.php"
		// Surface root credentials at the top level for the SPA's
		// legacy single-install render path.
		for _, d := range dbs {
			if d.InstallPath == "" {
				resp["db_name"] = d.Name
				resp["db_user"] = d.Username
				break
			}
		}
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}

func wordPressExtensionsFromProto(in []*agentv1.WordPressExtension) []wordPressExtension {
	out := make([]wordPressExtension, 0, len(in))
	for _, item := range in {
		out = append(out, wordPressExtension{
			Name:            item.GetName(),
			Title:           item.GetTitle(),
			Version:         item.GetVersion(),
			Status:          item.GetStatus(),
			UpdateAvailable: item.GetUpdateAvailable(),
			UpdateVersion:   item.GetUpdateVersion(),
		})
	}
	return out
}

// dbIdent builds an identifier of length len (incl. prefix) using
// base32 without padding. MySQL identifiers are case-insensitive
// and limited to 64 chars; the agent's DB provisioner already
// applies stricter validation, so producing alphanumeric +
// underscore output here is sufficient.
func dbIdent(prefix string, randLen int) (string, error) {
	buf := make([]byte, randLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("rand: %w", err)
	}
	enc := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf))
	if len(enc) > randLen {
		enc = enc[:randLen]
	}
	return prefix + enc, nil
}

// wordpressDocumentRoot returns the folder for installPath under the domain's
// current root. An empty root is the node's public_html default, named here
// before a path is appended, or "/blog" would leave the home dir.
func wordpressDocumentRoot(domain *models.Domain, installPath string) string {
	docRoot := domain.DocumentRoot
	if installPath == "" {
		return docRoot
	}
	base := docRoot
	if base == "" {
		base = "public_html"
	}
	return strings.TrimRight(base, "/") + installPath
}

// randomPassword emits len bytes of base32 (no padding) — about
// 5 bits of entropy per char.
func randomPassword(length int) (string, error) {
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("rand: %w", err)
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf)
	if len(enc) > length {
		enc = enc[:length]
	}
	return enc, nil
}
