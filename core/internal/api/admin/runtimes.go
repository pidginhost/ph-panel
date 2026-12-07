package admin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// runtimePayload is the JSON shape the admin SPA sends. Mirrors
// models.Runtime minus the timestamps + id (server-set on create,
// not editable on update).
type runtimePayload struct {
	Name           string                        `json:"name"`
	Version        string                        `json:"version"`
	Binary         string                        `json:"binary"`
	Args           []string                      `json:"args"`
	SocketType     string                        `json:"socket_type"`
	Packages       map[string][]string           `json:"packages"`
	ConfigTemplate string                        `json:"config_template"`
	NsjailProfile  string                        `json:"nsjail_profile"`
	Env            map[string]string             `json:"env"`
	HealthCheck    models.RuntimeHealthCheckSpec `json:"health_check"`
	Scope          []string                      `json:"scope"`
}

type runtimeMigrationRequest struct {
	TargetName     string   `json:"target_name"`
	TargetVersion  string   `json:"target_version"`
	Mode           string   `json:"mode"`
	CandidateScope []string `json:"candidate_scope"`
	DryRun         bool     `json:"dry_run"`
}

type runtimeMigrationAccount struct {
	ID          uuid.UUID  `json:"id"`
	Username    string     `json:"username"`
	MainDomain  string     `json:"main_domain"`
	Status      string     `json:"status"`
	NodeID      *uuid.UUID `json:"node_id,omitempty"`
	NodeName    string     `json:"node_name,omitempty"`
	BlockReason string     `json:"block_reason,omitempty"`
}

type runtimeMigrationResponse struct {
	SourceName    string                    `json:"source_name"`
	SourceVersion string                    `json:"source_version"`
	TargetName    string                    `json:"target_name"`
	TargetVersion string                    `json:"target_version"`
	Mode          string                    `json:"mode"`
	DryRun        bool                      `json:"dry_run"`
	Matched       int                       `json:"matched"`
	Migrated      int                       `json:"migrated"`
	Accounts      []runtimeMigrationAccount `json:"accounts"`
	Blocked       []runtimeMigrationAccount `json:"blocked"`
}

// ListRuntimes returns the operator catalog merged with the agent's
// built-in runtimes (php/node/python/static) as read-only entries, so the
// admin sees the same stacks tenants can already pick. Without the merge a
// fresh install shows an empty list here while the account view lists the
// built-ins (RuntimeChoicesFromCatalog), which reads as out-of-sync. The
// catalog table stays operator-managed; built-ins are synthesized in
// memory (BuiltIn=true, zero ID) and never persisted or pushed to agents.
// Admin-only via the existing route gate (handler.go scopes /admin to the
// owner role middleware).
func (h *Handler) ListRuntimes(w http.ResponseWriter, r *http.Request) {
	rows, err := h.runtimes.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "list_failed: "+err.Error())
		return
	}
	runtimes := service.RuntimesWithBuiltins(rows)
	// Catalog management is fleet-wide. Account editors request a node's
	// selectable subset so their options agree with update validation.
	if rawNodeID := r.URL.Query().Get("node_id"); rawNodeID != "" {
		nodeID, err := uuid.Parse(rawNodeID)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
			return
		}
		node, err := h.nodes.FindByID(r.Context(), nodeID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "node_lookup_failed")
			return
		}
		if node == nil {
			httputil.RespondError(w, http.StatusNotFound, "node_not_found")
			return
		}
		var capabilities []string
		if h.nodeHealth != nil {
			capabilities, err = h.nodeHealth.Capabilities(r.Context(), nodeID)
			if err != nil {
				httputil.RespondError(w, http.StatusInternalServerError, "node_capabilities_failed")
				return
			}
		}
		runtimes = slices.DeleteFunc(runtimes, func(rt models.Runtime) bool {
			return !service.ScopeMatchesLabels(rt.Scope, node.Labels) ||
				!service.RuntimeInstalledOnNode(capabilities, rt.Name, rt.Version)
		})
	}
	httputil.RespondJSON(w, http.StatusOK, runtimes)
}

// MigrateRuntimeAccounts moves tenants pinned to one runtime tuple
// onto another valid runtime. It is the operator helper used before
// deleting a runtime or narrowing its scope: account rows are changed
// in bulk, then normal account-updated events are emitted so the
// existing agent push hook restarts the tenant runtime with the new
// desired state.
func (h *Handler) MigrateRuntimeAccounts(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	source, err := h.runtimes.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "find_failed: "+err.Error())
		return
	}
	if source == nil {
		httputil.RespondError(w, http.StatusNotFound, "not_found")
		return
	}

	var req runtimeMigrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	req.TargetName = strings.TrimSpace(req.TargetName)
	req.TargetVersion = strings.TrimSpace(req.TargetVersion)
	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.Mode == "" {
		req.Mode = "all"
	}
	if req.TargetName == "" || req.TargetVersion == "" {
		httputil.RespondError(w, http.StatusBadRequest, "target_name and target_version required")
		return
	}
	if req.TargetName == source.Name && req.TargetVersion == source.Version {
		httputil.RespondError(w, http.StatusBadRequest, "target_must_differ")
		return
	}
	if req.Mode != "all" && req.Mode != "outside_scope" {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_mode")
		return
	}

	rows, err := h.runtimes.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_choices_failed")
		return
	}
	choices := service.RuntimeChoicesFromCatalog(rows)
	if !service.RuntimeChoiceValid(choices, req.TargetName, req.TargetVersion) {
		if _, ok := choices[req.TargetName]; !ok {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_runtime_name")
			return
		}
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_runtime_version")
		return
	}

	candidateScope := normalizeLabels(req.CandidateScope)
	var usages []repo.RuntimeAccountUsage
	if req.Mode == "outside_scope" {
		usages, err = h.runtimes.ListAccountsUsingRuntimeOutsideScope(r.Context(), source.Name, source.Version, candidateScope)
	} else {
		usages, err = h.runtimes.ListAccountsUsingRuntime(r.Context(), source.Name, source.Version)
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "list_accounts_failed: "+err.Error())
		return
	}

	resp := runtimeMigrationResponse{
		SourceName:    source.Name,
		SourceVersion: source.Version,
		TargetName:    req.TargetName,
		TargetVersion: req.TargetVersion,
		Mode:          req.Mode,
		DryRun:        req.DryRun,
		Matched:       len(usages),
		Accounts:      make([]runtimeMigrationAccount, 0, len(usages)),
	}

	targetRuntime, err := h.runtimes.FindByNameVersion(r.Context(), req.TargetName, req.TargetVersion)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "target_lookup_failed: "+err.Error())
		return
	}
	nodeCapabilities := make(map[uuid.UUID][]string)
	for _, usage := range usages {
		row := runtimeMigrationAccount{
			ID:         usage.Account.ID,
			Username:   usage.User.Username,
			MainDomain: usage.Account.MainDomain,
			Status:     usage.Account.Status,
			NodeID:     usage.Account.NodeID,
			NodeName:   usage.NodeName,
		}
		if targetRuntime != nil && len(targetRuntime.Scope) > 0 &&
			usage.Account.NodeID != nil && !service.ScopeMatchesLabels(targetRuntime.Scope, usage.Labels) {
			row.BlockReason = "target_runtime_not_available_on_node"
			resp.Blocked = append(resp.Blocked, row)
		} else if usage.Account.NodeID != nil && h.nodeHealth != nil {
			nodeID := *usage.Account.NodeID
			capabilities, seen := nodeCapabilities[nodeID]
			if !seen {
				capabilities, err = h.nodeHealth.Capabilities(r.Context(), nodeID)
				if err != nil {
					httputil.RespondError(w, http.StatusInternalServerError, "node_capabilities_failed")
					return
				}
				nodeCapabilities[nodeID] = capabilities
			}
			if !service.RuntimeInstalledOnNode(capabilities, req.TargetName, req.TargetVersion) {
				row.BlockReason = "target_runtime_not_installed_on_node"
				resp.Blocked = append(resp.Blocked, row)
			}
		}
		resp.Accounts = append(resp.Accounts, row)
	}

	if req.DryRun {
		httputil.RespondJSON(w, http.StatusOK, resp)
		return
	}
	if len(resp.Blocked) > 0 {
		httputil.RespondErrorData(w, http.StatusConflict, "runtime_migration_blocked", resp)
		return
	}

	accountIDs := make([]uuid.UUID, 0, len(usages))
	users := make(map[uuid.UUID]models.User, len(usages))
	for _, usage := range usages {
		accountIDs = append(accountIDs, usage.Account.ID)
		users[usage.Account.ID] = usage.User
	}
	updated, err := h.accounts.UpdateRuntimeForAccounts(r.Context(), accountIDs, req.TargetName, req.TargetVersion)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_migration_failed: "+err.Error())
		return
	}
	resp.Migrated = len(updated)
	for _, account := range updated {
		user := users[account.ID]
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventAccountUpdated, AccountID: account.ID,
			Account: &account, User: &user,
		})
	}
	h.audit.Log(r, models.AuditUpdate, "runtime_migration", id.String(), map[string]string{
		"source":   source.Name + "/" + source.Version,
		"target":   req.TargetName + "/" + req.TargetVersion,
		"mode":     req.Mode,
		"migrated": strconv.Itoa(resp.Migrated),
	})
	httputil.RespondJSON(w, http.StatusOK, resp)
}

// ListRuntimeLabels returns the distinct set of labels across every
// node — used by the admin SPA's runtime-scope multi-select.
func (h *Handler) ListRuntimeLabels(w http.ResponseWriter, r *http.Request) {
	labels, err := h.nodes.ListDistinctLabels(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "list_labels_failed: "+err.Error())
		return
	}
	httputil.RespondJSON(w, http.StatusOK, labels)
}

func (h *Handler) PushRuntimes(w http.ResponseWriter, r *http.Request) {
	if h.runtimePush == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "runtime_push_disabled")
		return
	}
	ok, errs := h.runtimePush.PushAll(r.Context())
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		out = append(out, err.Error())
	}
	h.audit.Log(r, models.AuditUpdate, "runtime_push", "fleet", map[string]string{
		"succeeded": strconv.Itoa(ok),
		"failed":    strconv.Itoa(len(errs)),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"success":   len(errs) == 0,
		"succeeded": ok,
		"errors":    out,
	})
}

// CreateRuntime inserts a new (name, version) row. The unique index
// on (name, version) returns 23505 on collision; we surface that as
// 409 so the SPA can show "already exists" without scraping pq error
// codes itself.
func (h *Handler) CreateRuntime(w http.ResponseWriter, r *http.Request) {
	req, err := decodeRuntimePayload(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Name == "" || req.Version == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name and version required")
		return
	}
	if code := validateRuntimeEnv(req.Env); code != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, code)
		return
	}
	rt := payloadToModel(req)
	if err := h.runtimes.Create(r.Context(), &rt); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "runtime_already_exists")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "create_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditCreate, "runtime", rt.ID.String(), map[string]string{
		"name": rt.Name, "version": rt.Version,
	})
	go h.pushRuntimesAsync()
	httputil.RespondJSON(w, http.StatusCreated, rt)
}

// UpdateRuntime overwrites everything except the (name, version)
// identity. Renames are explicit delete + create — keeps the audit
// trail honest and avoids a "renamed but pinned tenants don't know"
// foot-gun.
func (h *Handler) UpdateRuntime(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	existing, err := h.runtimes.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "find_failed: "+err.Error())
		return
	}
	if existing == nil {
		httputil.RespondError(w, http.StatusNotFound, "not_found")
		return
	}
	req, err := decodeRuntimePayload(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if code := validateRuntimeEnv(req.Env); code != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, code)
		return
	}
	merged := payloadToModel(req)
	merged.ID = existing.ID
	merged.Name = existing.Name
	merged.Version = existing.Version
	if !sameLabelSet(existing.Scope, merged.Scope) {
		count, err := h.runtimes.CountAccountsUsingRuntimeOutsideScope(r.Context(), merged.Name, merged.Version, merged.Scope)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "scope_check_failed: "+err.Error())
			return
		}
		if count > 0 {
			httputil.RespondError(w, http.StatusConflict, "runtime_scope_in_use")
			return
		}
	}
	if err := h.runtimes.Update(r.Context(), &merged); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "update_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "runtime", merged.ID.String(), map[string]string{
		"name": merged.Name, "version": merged.Version,
	})
	go h.pushRuntimesAsync()
	httputil.RespondJSON(w, http.StatusOK, merged)
}

// DeleteRuntime refuses to drop a runtime that's currently pinned
// by an active account (`accounts.runtime_name + runtime_version`).
// Returns 409 with the count so the operator can migrate first.
func (h *Handler) DeleteRuntime(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	existing, err := h.runtimes.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "find_failed: "+err.Error())
		return
	}
	if existing == nil {
		httputil.RespondError(w, http.StatusNotFound, "not_found")
		return
	}
	count, err := h.runtimes.CountTenantsUsing(r.Context(), existing.Name, existing.Version)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "count_failed: "+err.Error())
		return
	}
	if count > 0 {
		httputil.RespondError(w, http.StatusConflict, "runtime_in_use")
		return
	}
	if err := h.runtimes.Delete(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "delete_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditDelete, "runtime", id.String(), map[string]string{
		"name": existing.Name, "version": existing.Version,
	})
	go h.pushRuntimesAsync()
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// pushRuntimesAsync fires the panel→agent fan-out without blocking
// the HTTP response. Errors land in the structured log and the
// audit trail of the next user action; the operator can re-run the
// node-level "push" button if a node was offline.
func (h *Handler) pushRuntimesAsync() {
	if h.runtimePush == nil {
		return
	}
	ok, errs := h.runtimePush.PushAll(h.backgroundCtx())
	if len(errs) > 0 {
		slog.Warn("runtime fan-out had failures", "ok", ok, "errors", errs)
	}
}

// updateNodeLabelsRequest is the minimal shape for PATCH labels.
type updateNodeLabelsRequest struct {
	Labels []string `json:"labels"`
}

// UpdateNodeLabels replaces the node's label set. Triggers a
// runtime push so any newly-matching scoped runtimes land
// immediately + any runtimes the node no longer matches get
// removed from its operator dir.
func (h *Handler) UpdateNodeLabels(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	var req updateNodeLabelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	clean := normalizeLabels(req.Labels)
	count, err := h.runtimes.CountNodeAccountsOutsideRuntimeScope(r.Context(), id, clean)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "label_scope_check_failed: "+err.Error())
		return
	}
	if count > 0 {
		httputil.RespondError(w, http.StatusConflict, "node_label_runtime_in_use")
		return
	}
	if err := h.nodes.UpdateLabels(r.Context(), id, clean); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "node_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "update_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "node_labels", id.String(), map[string]string{
		"labels": strings.Join(clean, ","),
	})
	if h.runtimePush != nil {
		go func(nodeID uuid.UUID) {
			if err := h.runtimePush.PushNode(h.backgroundCtx(), nodeID); err != nil {
				// #nosec G706 -- nodeID is a uuid.UUID, slog uses structured key/value
				// args (not a format string), so log injection isn't possible here.
				slog.Warn("post-label runtime push failed", "node_id", nodeID, "error", err)
			}
		}(id)
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{"id": id, "labels": clean})
}

func decodeRuntimePayload(r *http.Request) (*runtimePayload, error) {
	var req runtimePayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, errors.New("invalid_request_body")
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Version = strings.TrimSpace(req.Version)
	return &req, nil
}

// runtimeEnvNameRE is the environment variable name the agent accepts: no
// '=', whitespace or control bytes.
var runtimeEnvNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const maxRuntimeEnvNameLen = 128

// validateRuntimeEnv applies the checks the agent runs on every runtime env
// entry before it writes the entry into the tenant's jail config, and returns
// an error code, or "" when env is acceptable. Definition env belongs to the
// operator, so like the agent it may set loader variables such as LD_PRELOAD;
// the agent's stricter tenant-env rules cover RuntimeConfig.env, which the
// panel never sets. Values are never echoed: they may hold secrets.
func validateRuntimeEnv(env map[string]string) string {
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if len(name) > maxRuntimeEnvNameLen || !runtimeEnvNameRE.MatchString(name) {
			return fmt.Sprintf("invalid_env_name:%.64q", name)
		}
		if strings.ContainsAny(env[name], "\x00\r\n") {
			return "invalid_env_value:" + name
		}
	}
	return ""
}

func payloadToModel(p *runtimePayload) models.Runtime {
	rt := models.Runtime{
		Name:           p.Name,
		Version:        p.Version,
		Binary:         p.Binary,
		Args:           append([]string(nil), p.Args...),
		SocketType:     p.SocketType,
		Packages:       normalizeRuntimePackages(p.Packages),
		ConfigTemplate: p.ConfigTemplate,
		NsjailProfile:  p.NsjailProfile,
		Env:            p.Env,
		HealthCheck:    p.HealthCheck,
		Scope:          normalizeLabels(p.Scope),
	}
	if rt.SocketType == "" {
		rt.SocketType = "unix"
	}
	return rt
}

func normalizeRuntimePackages(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	aliases := map[string]string{
		"debian":     "debian",
		"ubuntu":     "debian",
		"rhel":       "rhel",
		"redhat":     "rhel",
		"alma":       "rhel",
		"almalinux":  "rhel",
		"rocky":      "rhel",
		"rockylinux": "rhel",
	}
	out := make(map[string][]string, len(in))
	for rawKey, list := range in {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if canonical, ok := aliases[key]; ok {
			key = canonical
		}
		if key == "" {
			continue
		}
		for _, rawPkg := range list {
			pkg := strings.TrimSpace(rawPkg)
			if pkg == "" || slices.Contains(out[key], pkg) {
				continue
			}
			out[key] = append(out[key], pkg)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeLabels strips whitespace, drops empties, lowercases, and
// dedups while preserving first-seen order. Keeps the on-disk +
// network shape stable across edits.
func normalizeLabels(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func sameLabelSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	return slices.Equal(aa, bb)
}

// isUniqueViolation matches Postgres SQLSTATE 23505 without
// dragging the pq driver type into this file's import surface.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "duplicate key value") ||
		strings.Contains(s, "SQLSTATE 23505")
}
