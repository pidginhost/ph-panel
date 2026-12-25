package account

import (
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
	"github.com/pidginhost/ph-panel/core/internal/repo"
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
	// Refused, under the account lock, on a domain with static hosting on.
	if err := h.limits.AddSiteDatabase(r.Context(), dbRow); err != nil {
		if respondLimitError(w, err) {
			return
		}
		if errors.Is(err, service.ErrStaticSiteEnabled) {
			respondInstallTargetError(w, err)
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

// updateWordPressRequest updates at once after a backup that must fit into the
// request. With Background the answer is 202 with the id of a backup that may
// take hours. The client repeats the request with that BackupID: 202 while the
// backup runs, and the update itself once it is done.
type updateWordPressRequest struct {
	Path       string    `json:"path"`
	Background bool      `json:"background"`
	BackupID   uuid.UUID `json:"backup_id"`
}

// wordPressBackupMaxAge is how long a finished background backup may be used.
const wordPressBackupMaxAge = time.Hour

type updateWordPressResponse struct {
	Success          bool   `json:"success"`
	Pending          bool   `json:"pending,omitempty"`
	Path             string `json:"path"`
	BackupID         string `json:"backup_id"`
	BackupSnapshotID string `json:"backup_snapshot_id"`
	Message          string `json:"message"`
}

// maxWordPressBackups bounds the background backups of one panel process.
// Each keeps a database connection for as long as it runs.
const maxWordPressBackups = 4

// wordPressBackupStartTimeout bounds the wait for the backup repository, which
// a cleanup may hold.
const wordPressBackupStartTimeout = time.Minute

var errWordPressBackupsBusy = errors.New("too many backups before WordPress updates are running")

// startWordPressBackup starts the backup before an update as a background job
// and returns the id of its catalog row. A backup of the account that already
// runs serves as well.
func (h *Handler) startWordPressBackup(ctx context.Context, accountID uuid.UUID) (uuid.UUID, error) {
	if h.jobs == nil {
		return uuid.Nil, errors.New("background jobs are not configured")
	}
	running, err := h.backups.FindRunning(ctx, accountID, time.Now().Add(-service.JobStaleAfter))
	if err != nil {
		return uuid.Nil, err
	}
	if running != nil {
		return running.ID, nil
	}
	select {
	case h.wpBackups <- struct{}{}:
	default:
		return uuid.Nil, errWordPressBackupsBusy
	}

	ctx, cancel := context.WithTimeout(ctx, wordPressBackupStartTimeout)
	defer cancel()
	started := make(chan uuid.UUID, 1)
	failed := make(chan error, 1)
	if err := h.jobs.Go(ctx, "wordpress_update_backup", service.AccountMigrationJobTimeout, func(jobCtx context.Context) {
		defer func() { <-h.wpBackups }()
		// The request can only follow a backup that has a row. Until then the
		// job ends with the request.
		jobCtx, stop := context.WithCancel(jobCtx)
		defer stop()
		detach := context.AfterFunc(ctx, stop)
		_, err := h.backupSvc.RunTrackedBackup(jobCtx, accountID, models.BackupRetentionDaily, func(id uuid.UUID) {
			detach()
			started <- id
		})
		if err != nil {
			slog.WarnContext(jobCtx, "wp update: background backup failed", "account_id", accountID, "error", err)
			failed <- err
		}
	}); err != nil {
		<-h.wpBackups
		return uuid.Nil, err
	}
	select {
	case id := <-started:
		return id, nil
	case err := <-failed:
		return uuid.Nil, err
	case <-ctx.Done():
		return uuid.Nil, ctx.Err()
	}
}

// finishedWordPressBackup returns the account's background backup once it can
// protect an update. It answers the request itself in every other case.
func (h *Handler) finishedWordPressBackup(w http.ResponseWriter, r *http.Request, accountID, id uuid.UUID, installPath string) *models.Backup {
	row, err := h.backups.FindByID(r.Context(), id)
	switch {
	case errors.Is(err, repo.ErrBackupNotFound) || (err == nil && row.TenantID != accountID):
		httputil.RespondError(w, http.StatusNotFound, "backup_not_found")
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "backup_lookup_failed")
	case row.Status == models.BackupStatusPending || row.Status == models.BackupStatusRunning:
		httputil.RespondJSON(w, http.StatusAccepted, updateWordPressResponse{Pending: true, Path: installPath, BackupID: id.String()})
	case row.Status != models.BackupStatusSuccess || row.FinishedAt == nil || time.Since(*row.FinishedAt) > wordPressBackupMaxAge:
		httputil.RespondError(w, http.StatusConflict, "wordpress_update_backup_failed")
	default:
		return row
	}
	return nil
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
	var backup *models.Backup
	if req.BackupID != uuid.Nil {
		if backup = h.finishedWordPressBackup(w, r, accountID, req.BackupID, installPath); backup == nil {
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

	dbs, _ := h.databases.ListByDomain(r.Context(), domainID)
	dbRow := databaseAtPath(dbs, installPath)
	if dbRow == nil {
		httputil.RespondError(w, http.StatusNotFound, "wordpress_install_not_found")
		return
	}
	owners, err := h.databaseOwners(r.Context(), accountID)
	if err != nil {
		slog.Error("wp update: installed apps lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
		return
	}
	docRoot, recorded := wordpressFolderInUse(domain, dbRow, owners[dbRow.ID])

	// The folder may hold another WordPress by now. A config that does not
	// tell its database is enough only in a folder recorded for this install.
	files, err := h.applyPusher.FilesClient(r.Context(), *account.NodeID)
	if err == nil {
		defer func() { _ = files.Close() }()
	}
	found, err := readWordPressConfig(r.Context(), files, err, account, docRoot, dbRow.Name)
	if err != nil {
		slog.Error("wp update: folder check failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
		httputil.RespondError(w, http.StatusBadGateway, "wordpress_update_failed")
		return
	}
	if found != configOwn && (found != configUnclear || !recorded) {
		httputil.RespondError(w, http.StatusConflict, "wordpress_update_not_found")
		return
	}

	if backup == nil && req.Background {
		var id uuid.UUID
		if id, err = h.startWordPressBackup(r.Context(), accountID); err == nil {
			httputil.RespondJSON(w, http.StatusAccepted, updateWordPressResponse{Pending: true, Path: installPath, BackupID: id.String()})
			return
		}
	} else if backup == nil {
		backupCtx, cancelBackup := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancelBackup()
		backup, err = h.backupSvc.RunBackupForAccount(backupCtx, accountID, models.BackupRetentionDaily)
	}
	if errors.Is(err, errWordPressBackupsBusy) {
		httputil.RespondError(w, http.StatusServiceUnavailable, "wordpress_update_busy")
		return
	}
	if err != nil {
		slog.Error("wp update: pre-update backup failed", "account_id", accountID, "domain", domain.Name, "error", err) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
		httputil.RespondError(w, http.StatusConflict, "wordpress_update_backup_failed")
		return
	}

	updateCtx, cancelUpdate := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancelUpdate()
	updateResult, err := h.applyPusher.UpdateWordPress(updateCtx, *account.NodeID, &agentv1.UpdateWordPressRequest{
		TenantId:     accountID.String(),
		DocumentRoot: docRoot,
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

// UninstallWordPress removes the WordPress recorded for the (domain,
// install_path) pair the caller names: its files on the node, then its
// database. Without a record nothing is deleted: whose WordPress is in the
// folder is then not known, and a repeated request must not take the next one.
//
// The database is dropped when the node removed the files, now or on an
// earlier try, when the install failed or wrote nothing, or when the
// customer chose to keep the files. See removeWordPressFiles.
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
	if dbRow == nil {
		httputil.RespondError(w, http.StatusNotFound, "wordpress_install_not_found")
		return
	}

	// The work finishes even when the client goes away: a removal whose answer
	// is lost cannot be told from a site that is missing.
	ctx := context.WithoutCancel(r.Context())
	removal, err := h.removeWordPressFiles(ctx, account, dbRow.ID, keepFiles)
	if err != nil {
		slog.Error("wp uninstall: folder check failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "app_folder_check_failed")
		return
	}
	if removal.refusal != nil {
		removal.refusal.respond(w)
		return
	}
	if removal.nodeErr != nil {
		slog.Error("wp uninstall: files not removed", "account_id", accountID, "domain", domain.Name, "error", removal.nodeErr) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusBadGateway, removal.code)
		return
	}

	// An app install into an existing database does not take the account lock,
	// so one may have started while the node removed the files.
	inUse, err := databaseInUse(ctx, h.db, dbRow)
	if err != nil {
		slog.Error("wp uninstall: second check for apps failed; retaining record for retry", "account_id", accountID, "db_name", dbRow.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "uninstall_incomplete_retry")
		return
	}
	if inUse != nil {
		inUse.files = removal.files
		inUse.respond(w)
		return
	}

	// The row stays until the node confirms the drop, so a retry can finish
	// the uninstall.
	if err := h.dropDatabaseOnNode(ctx, *account.NodeID, dbRow); err != nil {
		slog.Warn("wp uninstall: agent db delete not confirmed; retaining record for retry", "account_id", accountID, "db_name", dbRow.Name, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusBadGateway, "uninstall_incomplete_retry")
		return
	}
	if err := h.databases.Delete(ctx, dbRow.ID); err != nil {
		slog.Error("wp uninstall: panel db row delete failed", "account_id", accountID, "db_id", dbRow.ID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "database_record_delete_failed")
		return
	}

	details := map[string]string{
		"domain":     domain.Name,
		"path":       installPath,
		"keep_files": strconv.FormatBool(keepFiles),
	}
	details["files"] = removal.files
	if removal.sentTo != "" {
		details["document_root"] = removal.sentTo // as sent to the node
	}
	h.audit.Log(r, models.AuditDelete, "wordpress_install", domain.ID.String(), details)

	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"success":             true,
		"files":               removal.files,
		"already_uninstalled": removal.sentTo == "" && !keepFiles,
		"path":                installPath,
		"message":             removal.message,
	})
}

// wordPressRemoval is how the removal of a WordPress's files ended. Without
// refusal and nodeErr its database and record can go.
type wordPressRemoval struct {
	refusal *folderRefusal // the panel sent the node nothing
	nodeErr error          // the node did not answer, or did not finish
	code    string         // the error code of nodeErr
	files   string         // wiped, kept, or partial when some may be gone
	sentTo  string         // the folder, when the node was asked to remove
	message string
}

// removeWordPressFiles decides what an uninstall may do, has the node remove
// the files, and records in the database's row how that ended.
//
// All of it happens under the account lock and on the row as it is then, so
// a second uninstall, an install or a folder change comes either before or
// after it. The node removes any WordPress it finds, so it is asked only when
// the wp-config.php in the recorded folder names the install's own database.
// No query runs outside the transaction while it is open.
func (h *Handler) removeWordPressFiles(ctx context.Context, account *models.Account, databaseID uuid.UUID, keepFiles bool) (*wordPressRemoval, error) {
	client, clientErr := h.applyPusher.FilesClient(ctx, *account.NodeID)
	if clientErr == nil {
		defer func() { _ = client.Close() }()
	}
	lockCtx, cancel := context.WithTimeout(ctx, appFolderLockLimit)
	defer cancel()
	tx, err := h.db.BeginTx(lockCtx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin removal: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	locked, err := repo.NewAccountRepo(tx).FindByIDForUpdate(lockCtx, account.ID)
	if err != nil || locked == nil {
		return nil, errors.Join(errors.New("lock account"), err)
	}
	databases := repo.NewDatabaseRepo(tx)
	// This row reserves the WordPress path. Direct database deletion
	// does not take the account lock.
	db, err := databases.FindByIDForUpdate(lockCtx, databaseID)
	if err != nil {
		return nil, fmt.Errorf("load database: %w", err)
	}
	if db == nil {
		return refuseRemoval(http.StatusNotFound, "wordpress_install_not_found"), nil
	}
	state := ""
	if db.FilesState != nil {
		state = *db.FilesState
	}
	if refusal, err := databaseInUse(lockCtx, tx, db); err != nil || refusal != nil {
		if refusal != nil && state == models.DatabaseFilesRemoved {
			refusal.files = "wiped"
		}
		return &wordPressRemoval{refusal: refusal}, err
	}
	if state == "" && time.Since(db.CreatedAt) < wordPressInstallLimit {
		return refuseRemoval(http.StatusConflict, "app_install_in_progress"), nil
	}
	// Files are deleted only for an install the node finished.
	if state == models.DatabaseFilesFailed || state == models.DatabaseFilesNone {
		return &wordPressRemoval{files: "kept"}, nil
	}

	install := &models.InstalledApp{AccountID: db.AccountID, InstallPath: db.InstallPath, DocumentRoot: db.DocumentRoot,
		DatabaseID: &db.ID, DatabaseOwned: true}
	if db.DomainID != nil {
		install.DomainID = *db.DomainID
	}
	folder, refusal, err := uninstallFolder(lockCtx, tx, locked, install, nil, wordPressFolderShared)
	if err != nil {
		return nil, err
	}
	// What keep_files leaves behind.
	kept := &wordPressRemoval{files: "kept"}
	asked := state == models.DatabaseFilesRemoving || state == models.DatabaseFilesRefused || state == models.DatabaseFilesRemoved
	if asked {
		kept.files = "partial"
	}
	// The node may have finished a removal whose answer was lost.
	unanswered := state == models.DatabaseFilesRemoving && time.Since(db.UpdatedAt) < wordPressRemovalTrust
	found := configUnclear
	if db.DocumentRoot != nil && (refusal == nil || asked) {
		found, err = readWordPressConfig(lockCtx, client, clientErr, locked, *db.DocumentRoot, db.Name)
		if err != nil {
			code := "wordpress_uninstall_failed"
			if state == "" {
				code = "app_install_state_unknown"
			}
			return &wordPressRemoval{nodeErr: err, code: code}, nil
		}
	}
	switch {
	case state == models.DatabaseFilesRemoved && (found == configMissing || found == configOther),
		unanswered && found == configMissing:
		// An earlier try removed the files and did not get further.
		return &wordPressRemoval{files: "wiped"}, nil
	case refusal != nil:
		if keepFiles {
			return kept, nil
		}
		return &wordPressRemoval{refusal: refusal}, nil
	case found == configOwn && keepFiles && state != models.DatabaseFilesRefused:
		return refuseRemoval(http.StatusConflict, "app_keep_files_not_needed"), nil
	case keepFiles:
		return kept, nil
	case found == configUnclear:
		return refuseRemoval(http.StatusConflict, "wordpress_files_unreadable"), nil
	case found != configOwn:
		return refuseRemoval(http.StatusConflict, "wordpress_files_not_found"), nil
	}

	nodeCtx, cancelNode := context.WithTimeout(lockCtx, appRemovalLimit)
	result, err := client.UninstallWordPress(nodeCtx, &agentv1.UninstallWordPressRequest{
		TenantId:     account.ID.String(),
		DocumentRoot: folder,
		// A sub-path install owns its directory. A root install shares
		// the site's with other content, so the directory stays.
		RemoveRoot: db.InstallPath != "",
	})
	cancelNode()
	out := &wordPressRemoval{files: "wiped", sentTo: folder, message: result.GetMessage()}
	switch {
	case err != nil:
		out.nodeErr, out.code = err, "wordpress_uninstall_failed"
		if removalNotStarted(err) {
			return out, nil
		}
		state = models.DatabaseFilesRemoving
	case result.GetAlreadyUninstalled() && !unanswered:
		// It was there a moment ago, and no earlier request to the node can
		// have removed it since.
		return refuseRemoval(http.StatusConflict, "wordpress_files_not_found"), nil
	case !result.GetSuccess():
		out.nodeErr = fmt.Errorf("node reported a failure: %s", result.GetMessage())
		out.code = "wordpress_uninstall_failed_on_agent: " + result.GetMessage()
		// It may have removed the WordPress and stopped at the folder, or
		// stopped before that, and then it would do so again.
		state = models.DatabaseFilesRemoving
		if found, err := readWordPressConfig(lockCtx, client, nil, locked, folder, db.Name); err == nil && found == configOwn {
			state = models.DatabaseFilesRefused
		}
	default:
		state = models.DatabaseFilesRemoved
	}
	err = databases.SetFilesState(lockCtx, db.ID, state)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		// The time under the lock can run out while the node works. Without
		// the mark a retry asks the customer before it drops the database, so
		// the uninstall goes on either way.
		_ = tx.Rollback()
		saveCtx, cancelSave := context.WithTimeout(ctx, 10*time.Second)
		defer cancelSave()
		if serr := h.databases.SetFilesState(saveCtx, db.ID, state); serr != nil {
			slog.Error("wp uninstall: recording the node's answer failed", "db_id", db.ID, "files_state", state, "error", errors.Join(err, serr))
		}
	}
	return out, nil
}

func refuseRemoval(status int, code string) *wordPressRemoval {
	return &wordPressRemoval{refusal: &folderRefusal{status: status, code: code}}
}

// removalNotStarted reports whether err shows that the node deleted nothing:
// it was never reached, or it rejected the request itself.
func removalNotStarted(err error) bool {
	switch status.Code(err) {
	case codes.NotFound, codes.InvalidArgument, codes.Unimplemented, codes.Unauthenticated, codes.PermissionDenied:
		return true
	case codes.Unavailable:
		return strings.Contains(err.Error(), "Error while dialing")
	}
	return false
}

// databaseInUse returns the refusal when an installed app uses the database
// of a WordPress. An app can be installed into any database of the account,
// so its domain does not matter, but apps of deleted domains are gone.
func databaseInUse(ctx context.Context, q repo.DBTX, db *models.Database) (*folderRefusal, error) {
	apps, err := repo.NewInstalledAppRepo(q).ListByAccount(ctx, db.AccountID)
	if err != nil {
		return nil, err
	}
	var refusal *folderRefusal
	for i := range apps {
		app := &apps[i]
		if app.DatabaseID == nil || *app.DatabaseID != db.ID {
			continue
		}
		if app.DatabaseOwned {
			return &folderRefusal{code: "wordpress_managed_as_app"}, nil
		}
		domain, err := repo.NewDomainRepo(q).FindByID(ctx, app.DomainID)
		if err != nil {
			return nil, fmt.Errorf("load domain of an app: %w", err)
		}
		if refusal != nil || domain == nil || domain.Status == models.DomainStatusDeleted {
			continue
		}
		name := domain.Name + app.InstallPath
		if app.SubdomainID != nil {
			sub, err := repo.NewSubdomainRepo(q).FindByID(ctx, *app.SubdomainID)
			if err != nil {
				return nil, fmt.Errorf("load subdomain of an app: %w", err)
			}
			if sub != nil {
				name = sub.Prefix + "." + domain.Name
			}
		}
		refusal = &folderRefusal{code: "wordpress_database_in_use", blockedBy: &folderUser{Kind: "app", Name: name, App: app.AppSlug}}
	}
	return refusal, nil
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

// wordPressRemovalTrust is how long a removal without an answer explains that
// the WordPress is gone. The node may have stopped before it deleted anything,
// and later on it is as likely that the customer moved the site, which then
// still needs its database.
const wordPressRemovalTrust = 24 * time.Hour

// withoutFiles reports whether the install of db is known to have no files.
// After a failed install some may be left.
func withoutFiles(db *models.Database) bool {
	return db.FilesState != nil && (*db.FilesState == models.DatabaseFilesNone || *db.FilesState == models.DatabaseFilesRemoved)
}

// wordPressConfig is what the wp-config.php in a folder says.
type wordPressConfig int

const (
	configUnclear wordPressConfig = iota // it is there, but its database is not clear
	configMissing
	configOwn   // it names the install's database
	configOther // it names another one
)

// readWordPressConfig reports whose WordPress is in docRoot. The panel makes
// up the database name for one install and sends it only to the node, which
// writes it to wp-config.php, so it tells this install from an earlier or
// later WordPress in the same folder. An error means that the node did not
// say, which is no sign that the WordPress is missing. clientErr is the
// error client was made with.
func readWordPressConfig(ctx context.Context, client *service.FilesClient, clientErr error, account *models.Account, docRoot, database string) (wordPressConfig, error) {
	if clientErr != nil {
		return configUnclear, clientErr
	}
	rel, ok := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(docRoot))
	if !ok {
		return configUnclear, nil
	}
	file := rel + "/wp-config.php"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stream, err := client.Files().Read(ctx, &agentv1.FileReadRequest{TenantId: account.ID.String(), Path: file})
	var config []byte
	for err == nil {
		if len(config) > 1<<20 {
			return configUnclear, nil
		}
		var chunk *agentv1.FileChunk
		chunk, err = stream.Recv()
		config = append(config, chunk.GetData()...)
	}
	if errors.Is(err, io.EOF) {
		return databaseInConfig(config, database), nil
	}
	if found, ok := configReadFailure(err, file); ok {
		return found, nil
	}
	return configUnclear, fmt.Errorf("read wp-config.php: %w", err)
}

// configReadFailure recognizes the answers of the node's file system about
// file. The node has no typed codes for them, only the text of its file
// worker. Anything else, a missing home or program included, is a fault of
// the node and says nothing about the file.
func configReadFailure(err error, file string) (wordPressConfig, bool) {
	detail, ok := strings.CutPrefix(status.Convert(err).Message(), "file worker read failed: ")
	if !ok {
		return configUnclear, false
	}
	detail, ok = strings.CutSuffix(detail, ": exit status 1")
	aboutFile := strings.HasPrefix(detail, "openat2 "+file+" beneath ") || strings.HasPrefix(detail, "read "+file+": ")
	if !ok || !aboutFile {
		return configUnclear, false
	}
	switch detail[strings.LastIndex(detail, ": ")+2:] {
	case "no such file or directory", "not a directory":
		return configMissing, true
	case "permission denied", "is a directory", "invalid cross-device link", "too many levels of symbolic links":
		return configUnclear, true
	}
	return configUnclear, false
}

var (
	dbNameDefine  = regexp.MustCompile(`(?i)(?:^|[^\w$>:])define\s*\(\s*(?:'DB_NAME'|"DB_NAME")\s*,`)
	literalString = regexp.MustCompile(`^\s*(?:'([^'\\]*)'|"([^"\\$]*)")\s*[,)]`)
)

// databaseInConfig compares the DB_NAME defines of a wp-config.php with
// database. Every one must be a plain string and all must agree: which of
// several PHP would reach is not known here.
func databaseInConfig(config []byte, database string) wordPressConfig {
	code := withoutPHPComments(string(config))
	found := configUnclear
	for _, at := range dbNameDefine.FindAllStringIndex(code, -1) {
		value := literalString.FindStringSubmatch(code[at[1]:])
		if value == nil {
			return configUnclear
		}
		this := configOther
		if value[1]+value[2] == database {
			this = configOwn
		}
		if found != configUnclear && found != this {
			return configUnclear
		}
		found = this
	}
	return found
}

// withoutPHPComments blanks the comments of PHP code and keeps its strings.
func withoutPHPComments(code string) string {
	var out strings.Builder
	for i := 0; i < len(code); {
		rest := code[i:]
		end := 1
		switch {
		case rest[0] == '\'' || rest[0] == '"':
			for end < len(rest) && rest[end] != rest[0] {
				if rest[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+1, len(rest))
			out.WriteString(rest[:end])
		case rest[0] == '#' || strings.HasPrefix(rest, "//"):
			if end = strings.IndexAny(rest, "\r\n"); end < 0 {
				end = len(rest)
			}
		case strings.HasPrefix(rest, "/*"):
			if end = strings.Index(rest[2:], "*/"); end < 0 {
				end = len(rest)
			} else {
				end += 4
			}
			out.WriteByte(' ')
		default:
			out.WriteByte(rest[0])
		}
		i += end
	}
	return out.String()
}

// dropDatabaseOnNode drops the database on the node and returns nil only
// when it is gone. The node rejects the delete of a database it does not
// have, which is what a retry meets after an earlier drop, so its absence is
// then confirmed by a read; a missing tenant answers that read the same way
// and proves nothing.
func (h *Handler) dropDatabaseOnNode(ctx context.Context, nodeID uuid.UUID, db *models.Database) error {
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

// databaseOwners returns the installed apps of the account that own a
// database, by that database. Its row carries an install path like that of a
// WordPress, but the app list manages it.
func (h *Handler) databaseOwners(ctx context.Context, accountID uuid.UUID) (map[uuid.UUID]*models.InstalledApp, error) {
	apps, err := h.installedApps.ListByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*models.InstalledApp)
	for i := range apps {
		if apps[i].DatabaseOwned && apps[i].DatabaseID != nil {
			out[*apps[i].DatabaseID] = &apps[i]
		}
	}
	return out, nil
}

// wordpressFolderInUse returns the folder status and update look in, and
// whether it is the one recorded for the install. Without a recorded one it
// is the domain's current folder, which may hold another WordPress. owner is
// the installed app that owns the database, if any.
func wordpressFolderInUse(domain *models.Domain, db *models.Database, owner *models.InstalledApp) (string, bool) {
	recorded := db.DocumentRoot
	if owner != nil {
		recorded = owner.DocumentRoot
	}
	if recorded != nil {
		return *recorded, true
	}
	return wordpressDocumentRoot(domain, db.InstallPath), false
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

	owners, err := h.databaseOwners(r.Context(), accountID)
	if err != nil {
		slog.Error("wp status: installed apps lookup failed", "domain_id", domainID, "error", err) // #nosec G706 -- slog JSON handler escapes structured values
		httputil.RespondError(w, http.StatusInternalServerError, "install_lookup_failed")
		return
	}

	entries := make([]installEntry, 0, len(dbs))
	rootInstalled := false
	for _, d := range dbs {
		path := d.InstallPath
		if path != "" && !strings.HasPrefix(path, "/") {
			continue // an app on a subdomain; its database names the folder
		}
		owner := owners[d.ID]
		docRoot, _ := wordpressFolderInUse(domain, &d, owner)
		installed := fileClient != nil && wordPressConfigFound(r.Context(), fileClient, account, docRoot)
		entry := installEntry{
			Path:         path,
			SiteURL:      scheme + "://" + domain.Name + path,
			LoginURL:     scheme + "://" + domain.Name + path + "/wp-login.php",
			DBName:       d.Name,
			DBUser:       d.Username,
			Installed:    installed,
			SSLPending:   sslPending,
			ManagedAsApp: owner != nil,
		}
		if owner == nil && d.FilesState != nil {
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
