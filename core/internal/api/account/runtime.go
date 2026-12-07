package account

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type runtimeResponse struct {
	Name    string              `json:"name"`
	Version string              `json:"version"`
	Choices map[string][]string `json:"choices"`
}

// GetRuntime returns the account's current runtime + the panel's
// supported (name, version) choices. The choices list is the
// authoritative source the SPA renders into a <select>; SPAs must
// not hardcode it because it will grow with each agent release.
func (h *Handler) GetRuntime(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	if account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	choices, err := h.runtimeChoicesForAccount(r.Context(), account)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_choices_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, runtimeResponse{
		Name:    account.RuntimeName,
		Version: account.RuntimeVersion,
		Choices: choices,
	})
}

type updateRuntimeRequest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// UpdateRuntime sets the tenant's runtime + version. Emits
// EventAccountUpdated on success so AgentPushHooks pushes a
// Tenant UPDATE carrying the new RuntimeConfig — the agent's
// runtime provisioner picks up the change on the next provision
// pass. The choice is checked against the locked account, so it is
// validated on the node the account is on when it commits.
func (h *Handler) UpdateRuntime(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	var req updateRuntimeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	var refused string
	var checkErr error
	account, err := h.accountSvc.EditAccount(r.Context(), accountID, func(accounts *repo.AccountRepo, account *models.Account) error {
		refused, checkErr = h.validateRuntimeForAccount(r.Context(), account, req.Name, req.Version)
		if checkErr != nil {
			return checkErr
		}
		if refused != "" {
			return errRuntimeRefused
		}
		_, err := accounts.UpdateRuntimeForAccounts(r.Context(), []uuid.UUID{account.ID}, req.Name, req.Version)
		return err
	})
	switch {
	case err == nil:
	case checkErr != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_validation_failed")
		return
	case refused != "":
		httputil.RespondError(w, http.StatusUnprocessableEntity, refused)
		return
	default:
		respondAccountEditError(w, err, "runtime_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "account_runtime", account.ID.String(),
		map[string]string{"name": req.Name, "version": req.Version})

	choices, err := h.runtimeChoicesForAccount(r.Context(), account)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_choices_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, runtimeResponse{
		Name:    account.RuntimeName,
		Version: account.RuntimeVersion,
		Choices: choices,
	})
}

var errRuntimeRefused = errors.New("runtime not available to the account")

// respondAccountEditError maps an AccountService.EditAccount error, using
// fallback for anything unexpected.
func respondAccountEditError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, service.ErrAccountNotFound):
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
	case errors.Is(err, service.ErrAccountBusy):
		httputil.RespondError(w, http.StatusConflict, "account_busy")
	default:
		httputil.RespondError(w, http.StatusInternalServerError, fallback)
	}
}

func (h *Handler) runtimeChoices(ctx context.Context) (map[string][]string, error) {
	rows, err := h.runtimes.List(ctx)
	if err != nil {
		return nil, err
	}
	return service.RuntimeChoicesFromCatalog(rows), nil
}

func (h *Handler) runtimeChoicesForAccount(ctx context.Context, account *models.Account) (map[string][]string, error) {
	rows, err := h.runtimes.List(ctx)
	if err != nil {
		return nil, err
	}
	if account.NodeID == nil {
		return service.RuntimeChoicesFromCatalog(rows), nil
	}
	node, err := h.nodes.FindByID(ctx, *account.NodeID)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return service.RuntimeChoicesFromCatalog(rows), nil
	}
	choices := service.RuntimeChoicesForLabels(rows, node.Labels)
	if h.nodeHealth == nil {
		return choices, nil
	}
	capabilities, err := h.nodeHealth.Capabilities(ctx, node.ID)
	if err != nil {
		return nil, err
	}
	return service.RuntimeChoicesInstalledOnNode(choices, capabilities), nil
}

func (h *Handler) validateRuntimeForAccount(ctx context.Context, account *models.Account, name, version string) (string, error) {
	choices, err := h.runtimeChoices(ctx)
	if err != nil {
		return "", err
	}
	if !service.RuntimeChoiceValid(choices, name, version) {
		if _, ok := choices[strings.TrimSpace(name)]; !ok {
			return "invalid_runtime_name", nil
		}
		return "invalid_runtime_version", nil
	}
	if account.NodeID != nil && h.nodeHealth != nil {
		capabilities, err := h.nodeHealth.Capabilities(ctx, *account.NodeID)
		if err != nil {
			return "", err
		}
		if !service.RuntimeInstalledOnNode(capabilities, name, version) {
			return "runtime_not_available_on_node", nil
		}
	}
	rt, err := h.runtimes.FindByNameVersion(ctx, name, version)
	if err != nil {
		return "", err
	}
	if rt == nil || len(rt.Scope) == 0 || account.NodeID == nil {
		return "", nil
	}
	node, err := h.nodes.FindByID(ctx, *account.NodeID)
	if err != nil {
		return "", err
	}
	if node != nil && !service.ScopeMatchesLabels(rt.Scope, node.Labels) {
		return "runtime_not_available_on_node", nil
	}
	return "", nil
}

// phpIniSetting drives SPA widget choice + per-Kind value cap.
type phpIniSetting struct {
	// Kind: "size" | "duration_seconds" | "int" | "bool" | "timezone".
	Kind string `json:"kind"`
	// Max in Kind's unit; 0 = no extra cap.
	Max int64 `json:"max,omitempty"`
}

// phpIniWhitelist gates which directives a tenant can override. It must list
// exactly the directives in the agent's phpIniOverrides allowlist
// (internal/provisioner/runtime/php_ini.go in phpanel-server-agent), with a
// matching value syntax: the agent fails the tenant's provisioning pass on a
// directive or value it does not accept.
var phpIniWhitelist = map[string]phpIniSetting{
	"memory_limit":           {Kind: "size", Max: 2048},
	"max_execution_time":     {Kind: "duration_seconds", Max: 600},
	"max_input_time":         {Kind: "duration_seconds", Max: 600},
	"post_max_size":          {Kind: "size", Max: 512},
	"upload_max_filesize":    {Kind: "size", Max: 512},
	"max_file_uploads":       {Kind: "int", Max: 100},
	"max_input_vars":         {Kind: "int", Max: 10000},
	"display_errors":         {Kind: "bool"},
	"error_reporting":        {Kind: "int", Max: 32767},
	"date.timezone":          {Kind: "timezone"},
	"default_socket_timeout": {Kind: "duration_seconds", Max: 600},
	"session.gc_maxlifetime": {Kind: "duration_seconds", Max: 86400},
}

// sizeRE matches PHP shorthand like "256M", "2G", or plain bytes.
var sizeRE = regexp.MustCompile(`^([0-9]+)([KMG]?)$`)

// Overrides are written into the tenant's php-fpm pool file as
// php_admin_value lines, so a value may only hold characters the ini parser
// takes literally: a line break starts a new directive, '[' a section, ';' a
// comment, quotes and '=' change tokenisation, "${...}" expands variables and
// operators such as '&' or '~' build expressions. timezoneRE is the agent's
// time zone name syntax; the size, integer and bool checks admit none of
// those characters either.
var timezoneRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+/-]*$`)

// maxPHPIniValueLen is the agent's cap on an override value.
const maxPHPIniValueLen = 128

type phpIniResponse struct {
	Overrides map[string]string        `json:"overrides"`
	Allowed   map[string]phpIniSetting `json:"allowed"`
}

// GetPHPIniOverrides returns current overrides + allowed-directive map.
func (h *Handler) GetPHPIniOverrides(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	overrides := account.PHPIniOverrides
	if overrides == nil {
		overrides = map[string]string{}
	}
	httputil.RespondJSON(w, http.StatusOK, phpIniResponse{
		Overrides: overrides,
		Allowed:   phpIniWhitelist,
	})
}

type updatePHPIniRequest struct {
	Overrides map[string]string `json:"overrides"`
}

// UpdatePHPIniOverrides replaces the map. Empty val clears a key;
// unknown keys / cap-violations 422 with the key in the error code.
func (h *Handler) UpdatePHPIniOverrides(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	var req updatePHPIniRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	clean := map[string]string{}
	for key, raw := range req.Overrides {
		setting, ok := phpIniWhitelist[key]
		if !ok {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "unknown_key:"+key)
			return
		}
		val := strings.TrimSpace(raw)
		if val == "" {
			continue
		}
		if errMsg := validatePHPIniValue(setting, val); errMsg != "" {
			httputil.RespondError(w, http.StatusUnprocessableEntity, errMsg+":"+key)
			return
		}
		clean[key] = val
	}

	if _, err := h.accountSvc.EditAccount(r.Context(), accountID, func(accounts *repo.AccountRepo, account *models.Account) error {
		return accounts.UpdatePHPIniOverrides(r.Context(), account.ID, clean)
	}); err != nil {
		respondAccountEditError(w, err, "ini_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "account_php_ini", accountID.String(),
		map[string]string{"keys": strings.Join(mapKeys(clean), ",")})

	httputil.RespondJSON(w, http.StatusOK, phpIniResponse{
		Overrides: clean,
		Allowed:   phpIniWhitelist,
	})
}

// validatePHPIniValue returns "" or an error tag like "invalid_size".
func validatePHPIniValue(setting phpIniSetting, val string) string {
	if len(val) > maxPHPIniValueLen {
		return "value_too_long"
	}
	switch setting.Kind {
	case "size":
		mb, ok := parseSizeMB(val)
		if !ok {
			return "invalid_size"
		}
		if setting.Max > 0 && mb > setting.Max {
			return "exceeds_cap"
		}
	case "duration_seconds", "int":
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return "invalid_int"
		}
		if setting.Max > 0 && n > setting.Max {
			return "exceeds_cap"
		}
	case "bool":
		switch strings.ToLower(val) {
		case "on", "off", "true", "false", "0", "1":
		default:
			return "invalid_bool"
		}
	case "timezone":
		if !timezoneRE.MatchString(val) {
			return "invalid_timezone"
		}
	default:
		return "unsupported_kind"
	}
	return ""
}

// parseSizeMB rounds PHP shorthand sizes up to MiB so even a single byte
// above a cap is rejected. Plain int = bytes. Callers trim whitespace and
// store the validated form.
func parseSizeMB(val string) (int64, bool) {
	v := strings.ToUpper(val)
	m := sizeRE.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	divisor := int64(1)
	switch m[2] {
	case "":
		divisor = 1024 * 1024
	case "K":
		divisor = 1024
	case "M":
		return n, true
	case "G":
		if n > math.MaxInt64/1024 {
			return 0, false
		}
		return n * 1024, true
	}
	mb := n / divisor
	if n%divisor != 0 {
		mb++
	}
	return mb, true
}

func mapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
