package account

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type protectedDirectoryRequest struct {
	Path  string                          `json:"path"`
	Realm string                          `json:"realm"`
	Users []protectedDirectoryUserRequest `json:"users"`
}

type protectedDirectoryUserRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// ListProtectedDirectories returns the domain's protected folders. A folder
// with not_applied set has a name the node refuses, so it is not protected.
func (h *Handler) ListProtectedDirectories(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	dirs, err := h.protected.ListByDomain(r.Context(), domain.AccountID, domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directories_list_failed")
		return
	}
	for i := range dirs {
		dirs[i].NotApplied = !models.ValidProtectedPath(dirs[i].Path)
	}
	httputil.RespondJSON(w, http.StatusOK, dirs)
}

func (h *Handler) CreateProtectedDirectory(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	req, ok := readProtectedDirectoryRequest(w, r)
	if !ok {
		return
	}
	pathValue, realm, users, ok := normalizeProtectedDirectoryInput(w, req)
	if !ok || refuseEncodedPath(w, pathValue) {
		return
	}
	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	if !siteRulesAllowProtectedDirectory(w, r, tx, domain, pathValue) {
		return
	}
	dir := &models.ProtectedDirectory{
		AccountID: domain.AccountID,
		DomainID:  domain.ID,
		Path:      pathValue,
		Realm:     realm,
	}
	if err := repo.NewProtectedDirectoryRepo(tx).Create(r.Context(), dir, users); err != nil {
		httputil.RespondError(w, http.StatusConflict, "protected_directory_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directory_save_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{Type: service.EventDomainUpdated, AccountID: domain.AccountID, Domain: domain})
	h.audit.Log(r, models.AuditCreate, "protected_directory", dir.ID.String(), map[string]string{"domain": domain.Name, "path": pathValue})
	httputil.RespondJSON(w, http.StatusCreated, dir)
}

func (h *Handler) UpdateProtectedDirectory(w http.ResponseWriter, r *http.Request) {
	dir, domain, ok := h.protectedDirectoryFromParam(w, r)
	if !ok {
		return
	}
	req, ok := readProtectedDirectoryRequest(w, r)
	if !ok {
		return
	}
	pathValue, realm, users, ok := normalizeProtectedDirectoryInput(w, req)
	if !ok || (pathValue != dir.Path && refuseEncodedPath(w, pathValue)) {
		return
	}
	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	if !siteRulesAllowProtectedDirectory(w, r, tx, domain, pathValue) {
		return
	}
	dir.Path = pathValue
	dir.Realm = realm
	if err := repo.NewProtectedDirectoryRepo(tx).Update(r.Context(), dir, users); err != nil {
		httputil.RespondError(w, http.StatusConflict, "protected_directory_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directory_save_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{Type: service.EventDomainUpdated, AccountID: domain.AccountID, Domain: domain})
	h.audit.Log(r, models.AuditUpdate, "protected_directory", dir.ID.String(), map[string]string{"domain": domain.Name, "path": pathValue})
	httputil.RespondJSON(w, http.StatusOK, dir)
}

func (h *Handler) DeleteProtectedDirectory(w http.ResponseWriter, r *http.Request) {
	dir, domain, ok := h.protectedDirectoryFromParam(w, r)
	if !ok {
		return
	}
	if err := h.protected.Delete(r.Context(), dir.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directory_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{Type: service.EventDomainUpdated, AccountID: domain.AccountID, Domain: domain})
	h.audit.Log(r, models.AuditDelete, "protected_directory", dir.ID.String(), map[string]string{"domain": domain.Name, "path": dir.Path})
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) accountDomainFromParam(w http.ResponseWriter, r *http.Request) (*models.Domain, bool) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return nil, false
	}
	return h.accountDomainByID(w, r, domainID)
}

func (h *Handler) accountDomainByID(w http.ResponseWriter, r *http.Request, domainID uuid.UUID) (*models.Domain, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return nil, false
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, false
	}
	return domain, true
}

func (h *Handler) protectedDirectoryFromParam(w http.ResponseWriter, r *http.Request) (*models.ProtectedDirectory, *models.Domain, bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	dirID, err := uuid.Parse(chi.URLParam(r, "protectedID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_protected_directory_id")
		return nil, nil, false
	}
	dir, err := h.protected.FindByID(r.Context(), dirID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directory_lookup_failed")
		return nil, nil, false
	}
	if dir == nil || dir.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "protected_directory_not_found")
		return nil, nil, false
	}
	domain, err := h.domains.FindByID(r.Context(), dir.DomainID)
	if err != nil || domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, nil, false
	}
	return dir, domain, true
}

func readProtectedDirectoryRequest(w http.ResponseWriter, r *http.Request) (protectedDirectoryRequest, bool) {
	var req protectedDirectoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return req, false
	}
	return req, true
}

func normalizeProtectedDirectoryInput(w http.ResponseWriter, req protectedDirectoryRequest) (string, string, []models.ProtectedDirectoryUser, bool) {
	pathValue, errCode := normalizeProtectedDirectoryPath(req.Path)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return "", "", nil, false
	}
	realm := strings.TrimSpace(req.Realm)
	if realm == "" {
		realm = models.DefaultProtectedRealm
	}
	if len(realm) > 120 || !models.ValidProtectedRealm(realm) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_protected_directory_realm")
		return "", "", nil, false
	}
	if len(req.Users) == 0 || len(req.Users) > 10 {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_protected_directory_users")
		return "", "", nil, false
	}
	seen := map[string]struct{}{}
	users := make([]models.ProtectedDirectoryUser, 0, len(req.Users))
	for _, input := range req.Users {
		username := strings.TrimSpace(input.Username)
		if !validProtectedDirectoryUsername(username) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_protected_directory_username")
			return "", "", nil, false
		}
		if _, ok := seen[strings.ToLower(username)]; ok {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "duplicate_protected_directory_username")
			return "", "", nil, false
		}
		seen[strings.ToLower(username)] = struct{}{}
		if input.Password == "" {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "protected_directory_password_required")
			return "", "", nil, false
		}
		hash, err := auth.HashPassword(input.Password)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "protected_directory_hash_failed")
			return "", "", nil, false
		}
		users = append(users, models.ProtectedDirectoryUser{Username: username, PasswordHash: hash})
	}
	return pathValue, realm, users, true
}

func siteRulesAllowProtectedDirectory(w http.ResponseWriter, r *http.Request, tx *sql.Tx, domain *models.Domain, pathValue string) bool {
	rules, err := repo.NewDomainDirectoryIndexRuleRepo(tx).ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rules_list_failed")
		return false
	}
	if directoryIndexRulesOverlapProtectedPath(pathValue, rules) {
		httputil.RespondError(w, http.StatusConflict, "protected_directory_overlaps_directory_index_rule")
		return false
	}
	// A front controller at or inside the folder would serve it without
	// the password.
	siteRules, err := repo.NewDomainSiteRuleRepo(tx).ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
		return false
	}
	protected := []models.ProtectedDirectory{{Path: pathValue}}
	for _, rule := range siteRules {
		if rule.Kind == models.SiteRuleFrontController && models.FrontControllerInsideProtected(rule.Path, protected) {
			httputil.RespondError(w, http.StatusConflict, "protected_directory_overlaps_front_controller")
			return false
		}
	}
	redirects, err := repo.NewDomainRedirectRepo(tx).ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "redirects_list_failed")
		return false
	}
	for _, redirect := range redirects {
		if models.RedirectOnProtectedPath(redirect, pathValue) {
			httputil.RespondError(w, http.StatusConflict, "protected_directory_overlaps_redirect")
			return false
		}
	}
	return true
}

func normalizeProtectedDirectoryPath(input string) (string, string) {
	raw := strings.TrimSpace(input)
	if raw == "" {
		return "", "invalid_protected_directory_path"
	}
	if strings.Contains(raw, "\\") || strings.Contains(raw, "\x00") {
		return "", "invalid_protected_directory_path"
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", "invalid_protected_directory_path"
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "." {
		cleaned = "/"
	}
	if !models.ValidProtectedPath(cleaned) {
		return "", "invalid_protected_directory_path"
	}
	return cleaned, ""
}

var encodedPathEscape = regexp.MustCompile("%[0-9a-fA-F]{2}")

// refuseEncodedPath answers 422 for a path with percent escapes. nginx
// matches the decoded path, so "/my%20files" would leave "/my files" open. A
// stored folder may really have such a name, so only a new path is checked.
func refuseEncodedPath(w http.ResponseWriter, p string) bool {
	if !encodedPathEscape.MatchString(p) {
		return false
	}
	httputil.RespondError(w, http.StatusUnprocessableEntity, "protected_directory_path_encoded")
	return true
}

func validProtectedDirectoryUsername(username string) bool {
	if username == "" || len(username) > 64 {
		return false
	}
	for _, r := range username {
		if r == ':' || r == '/' || r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
