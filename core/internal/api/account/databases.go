package account

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/dbident"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// supportedDBEngines caps what the panel accepts on CREATE. The agent
// provisioner handles all three; panel validates at the edge to keep
// the API surface unambiguous and rejects typos / unsupported engines
// before a push round-trip happens.
var supportedDBEngines = map[string]bool{
	"mysql":      true,
	"mariadb":    true,
	"postgresql": true,
}

var supportedDBPrivileges = map[string]bool{
	"ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true,
	"CREATE": true, "DROP": true, "ALTER": true, "INDEX": true,
}

// databasePrefix returns the "<username>_" prefix the account's database
// and database-user names must carry (see dbident).
func (h *Handler) databasePrefix(ctx context.Context, accountID uuid.UUID) (string, error) {
	acct, err := h.accounts.FindByID(ctx, accountID)
	if err != nil {
		return "", fmt.Errorf("load account: %w", err)
	}
	if acct == nil {
		return "", fmt.Errorf("account %s not found", accountID)
	}
	user, err := h.users.FindByID(ctx, acct.UserID)
	if err != nil {
		return "", fmt.Errorf("load account user: %w", err)
	}
	if user == nil {
		return "", fmt.Errorf("account %s has no user", accountID)
	}
	prefix := dbident.Prefix(user.Username)
	if prefix == "" {
		return "", fmt.Errorf("account %s has an empty username", accountID)
	}
	return prefix, nil
}

// GetDatabaseNaming tells the client which prefix new database and
// database-user names must start with, so the form can show it instead of
// deriving it from the username itself.
func (h *Handler) GetDatabaseNaming(w http.ResponseWriter, r *http.Request) {
	prefix, err := h.databasePrefix(r.Context(), mw.AccountIDFromCtx(r.Context()))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_naming_lookup_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"prefix": prefix})
}

// respondDatabaseCreateError maps a DatabaseRepo.Create failure to a stable
// error code. A name another account holds is a conflict, as is a duplicate
// within the account; nothing else is the caller's doing.
func respondDatabaseCreateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repo.ErrDatabaseNameTaken):
		httputil.RespondError(w, http.StatusConflict, "database_name_taken")
	case errors.Is(err, repo.ErrDatabaseUserTaken):
		httputil.RespondError(w, http.StatusConflict, "database_user_taken")
	case isUniqueViolation(err):
		httputil.RespondError(w, http.StatusConflict, "database_already_exists")
	case errors.Is(err, repo.ErrDbClusterCapacity):
		httputil.RespondError(w, http.StatusConflict, "db_cluster_capacity_reached")
	case errors.Is(err, repo.ErrDbClusterUnavailable):
		httputil.RespondError(w, http.StatusConflict, "db_cluster_unavailable")
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "database_create_failed")
	}
}

// ListDatabases returns every database owned by the calling account,
// sorted by name. Passwords never appear in responses — only in the
// transient CREATE event that reaches the agent.
func (h *Handler) ListDatabases(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	dbs, err := h.databases.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "databases_list_failed")
		return
	}
	endpoint, err := h.databaseEndpoints(r.Context(), accountID)
	if err != nil {
		slog.ErrorContext(r.Context(), "list databases: resolve connection host", "account_id", accountID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "databases_list_failed")
		return
	}
	out := make([]databaseView, 0, len(dbs))
	for _, db := range dbs {
		view := databaseView{Database: db}
		view.Host, view.Port = endpoint(db.Engine)
		out = append(out, view)
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// databaseView is a database plus where the account's apps reach it. The
// endpoint is resolved for each response and is not stored.
type databaseView struct {
	models.Database
	Host string `json:"host"`
	// Port is left out when the engine's default port applies.
	Port int `json:"port,omitempty"`
}

type createDatabaseRequest struct {
	Name     string `json:"name"`
	Engine   string `json:"engine"`
	Username string `json:"username"`
	// Password is optional on the wire — when blank the panel
	// generates a cryptographically-random one and returns it in the
	// response EXACTLY ONCE. The panel never persists the password;
	// the agent stores its own hashed copy in its secret store.
	Password string `json:"password,omitempty"`
}

type createDatabaseResponse struct {
	Database databaseView `json:"database"`
	// Password is returned ONCE on create so the operator can save it.
	// The field is absent from every subsequent list/detail response.
	// UI copy-to-clipboard is the intended flow.
	Password string `json:"password"`
}

type databasePasswordResponse struct {
	Database *models.Database `json:"database"`
	// Password is set only when the panel generated the rotated
	// credential. Caller-supplied passwords are not echoed.
	Password string `json:"password,omitempty"`
}

type createDatabaseUserRequest struct {
	Engine   string `json:"engine"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
}

type databaseUserPasswordResponse struct {
	User     *models.DatabaseUser `json:"user"`
	Password string               `json:"password,omitempty"`
}

type updateDatabaseUserGrantsRequest struct {
	Grants []struct {
		DatabaseID string   `json:"database_id"`
		Privileges []string `json:"privileges"`
	} `json:"grants"`
}

// CreateDatabase provisions a new database + user. The panel persists
// only the identifying fields (name, engine, username); the password
// is handed to the agent via the CREATE event and returned to the
// caller once so they can save it. After that the credential lives
// only in the agent's secret store.
func (h *Handler) CreateDatabase(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())

	var req createDatabaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	req.Engine = strings.ToLower(strings.TrimSpace(req.Engine))
	req.Username = strings.TrimSpace(req.Username)

	prefix, err := h.databasePrefix(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_naming_lookup_failed")
		return
	}

	// Resolved before the insert: once the database exists the response
	// carries its one-time password and must not fail.
	endpoint, err := h.databaseEndpoints(r.Context(), accountID)
	if err != nil {
		slog.ErrorContext(r.Context(), "create database: resolve connection host", "account_id", accountID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}

	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "name", req.Name)
	httputil.ValidateRequired(errs, "engine", req.Engine)
	httputil.ValidateRequired(errs, "username", req.Username)
	if req.Name != "" {
		if err := dbident.ValidateOwned(req.Engine, prefix, req.Name); err != nil {
			errs["name"] = err.Error()
		}
	}
	if req.Username != "" {
		if err := dbident.ValidateOwned(req.Engine, prefix, req.Username); err != nil {
			errs["username"] = err.Error()
		}
	}
	if req.Engine != "" && !supportedDBEngines[req.Engine] {
		errs["engine"] = fmt.Sprintf("unsupported engine: %s", req.Engine)
	}
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}

	password := strings.TrimSpace(req.Password)
	generated := false
	if password == "" {
		pw, err := generateDBPassword()
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "password_generate_failed")
			return
		}
		password = pw
		generated = true
	}

	db := &models.Database{
		AccountID: accountID,
		Name:      req.Name,
		Engine:    req.Engine,
		Username:  req.Username,
	}
	if err := h.limits.AddDatabase(r.Context(), db); err != nil {
		if respondLimitError(w, err) {
			return
		}
		respondDatabaseCreateError(w, err)
		return
	}

	// Emit with the transient password attached. onDatabaseCreated
	// reads it from the event, builds the ChangeRequest, dispatches.
	// Neither the event bus nor the panel DB retains the password
	// after Emit returns.
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDatabaseCreated, AccountID: accountID,
		Database: db, DatabasePassword: password,
	})
	h.audit.Log(r, models.AuditCreate, "database", db.ID.String(), map[string]string{
		"name":   req.Name,
		"engine": req.Engine,
	})

	resp := createDatabaseResponse{Database: databaseView{Database: *db}}
	resp.Database.Host, resp.Database.Port = endpoint(db.Engine)
	if generated {
		// Only surface auto-generated passwords in the response. When
		// the operator supplied one, echoing it back is dead weight:
		// they already have the value and echoing credentials widens
		// the blast radius if the response is accidentally logged.
		resp.Password = password
	}
	httputil.RespondJSON(w, http.StatusCreated, resp)
}

// RotateDatabasePassword sends a new transient database password to the owning
// agent. The panel never stores the plaintext credential; when the caller omits
// a password, a generated one is returned exactly once.
func (h *Handler) RotateDatabasePassword(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	dbID, err := uuid.Parse(chi.URLParam(r, "databaseID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_database_id")
		return
	}
	db, err := h.databases.FindByID(r.Context(), dbID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_lookup_failed")
		return
	}
	if db == nil || db.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "database_not_found")
		return
	}

	var req struct {
		Password string `json:"password,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	password := strings.TrimSpace(req.Password)
	generated := false
	if password == "" {
		pw, err := generateDBPassword()
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "password_generate_failed")
			return
		}
		password = pw
		generated = true
	}

	if err := h.databases.Touch(r.Context(), db.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_password_update_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDatabaseUpdated, AccountID: accountID,
		Database: db, DatabasePassword: password,
	})
	h.audit.Log(r, models.AuditUpdate, "database", db.ID.String(), map[string]string{
		"name":  db.Name,
		"field": "password",
	})

	resp := databasePasswordResponse{Database: db}
	if generated {
		resp.Password = password
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}

// DeleteDatabase drops the database + user on the agent and removes
// the panel row. Load-before-delete so the event carries name + engine
// for the agent-side lookup.
func (h *Handler) DeleteDatabase(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	dbID, err := uuid.Parse(chi.URLParam(r, "databaseID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_database_id")
		return
	}
	db, err := h.databases.FindByID(r.Context(), dbID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_lookup_failed")
		return
	}
	if db == nil || db.AccountID != accountID {
		// Defensive — ownership mismatch is the same as "not found"
		// from the caller's perspective. Revealing the row exists
		// to a non-owner leaks metadata.
		httputil.RespondError(w, http.StatusNotFound, "database_not_found")
		return
	}

	if err := h.databases.Delete(r.Context(), dbID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDatabaseDeleted, AccountID: accountID, Database: db,
	})
	h.audit.Log(r, models.AuditDelete, "database", dbID.String(), map[string]string{
		"name": db.Name,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ListDatabaseUsers(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	users, err := h.dbUsers.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_users_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, users)
}

func (h *Handler) CreateDatabaseUser(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	var req createDatabaseUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	req.Engine = strings.ToLower(strings.TrimSpace(req.Engine))
	req.Username = strings.TrimSpace(req.Username)
	prefix, err := h.databasePrefix(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_naming_lookup_failed")
		return
	}
	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "engine", req.Engine)
	httputil.ValidateRequired(errs, "username", req.Username)
	if req.Engine != "" && !supportedDBEngines[req.Engine] {
		errs["engine"] = fmt.Sprintf("unsupported engine: %s", req.Engine)
	}
	if req.Username != "" {
		if err := dbident.ValidateOwned(req.Engine, prefix, req.Username); err != nil {
			errs["username"] = err.Error()
		}
	}
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}
	password := strings.TrimSpace(req.Password)
	generated := false
	if password == "" {
		pw, err := generateDBPassword()
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "password_generate_failed")
			return
		}
		password = pw
		generated = true
	}
	user := &models.DatabaseUser{AccountID: accountID, Engine: req.Engine, Username: req.Username}
	if err := h.limits.AddDatabaseUser(r.Context(), user); err != nil {
		if respondLimitError(w, err) {
			return
		}
		switch {
		case errors.Is(err, repo.ErrDatabaseUserTaken):
			httputil.RespondError(w, http.StatusConflict, "database_user_taken")
		case isUniqueViolation(err):
			httputil.RespondError(w, http.StatusConflict, "database_user_already_exists")
		default:
			httputil.RespondError(w, http.StatusInternalServerError, "database_user_create_failed")
		}
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type:                 service.EventDatabaseUserCreated,
		AccountID:            accountID,
		DatabaseUser:         user,
		DatabaseUserPassword: password,
	})
	h.audit.Log(r, models.AuditCreate, "database_user", user.ID.String(), map[string]string{
		"username": user.Username,
		"engine":   user.Engine,
	})
	resp := databaseUserPasswordResponse{User: user}
	if generated {
		resp.Password = password
	}
	httputil.RespondJSON(w, http.StatusCreated, resp)
}

func (h *Handler) UpdateDatabaseUserGrants(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	user, ok := h.loadOwnedDatabaseUser(w, r, accountID)
	if !ok {
		return
	}
	var req updateDatabaseUserGrantsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	grants := make([]models.DatabaseGrant, 0, len(req.Grants))
	for _, item := range req.Grants {
		dbID, err := uuid.Parse(strings.TrimSpace(item.DatabaseID))
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_database_id")
			return
		}
		db, err := h.databases.FindByID(r.Context(), dbID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "database_lookup_failed")
			return
		}
		if db == nil || db.AccountID != accountID {
			httputil.RespondError(w, http.StatusNotFound, "database_not_found")
			return
		}
		if normalizeDBEngine(db.Engine) != normalizeDBEngine(user.Engine) {
			httputil.RespondError(w, http.StatusBadRequest, "database_engine_mismatch")
			return
		}
		privileges, err := normalizeDBPrivileges(item.Privileges)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(privileges) == 0 {
			continue
		}
		grants = append(grants, models.DatabaseGrant{DatabaseID: db.ID, DatabaseName: db.Name, Privileges: privileges})
	}
	if err := h.dbUsers.SetGrants(r.Context(), user.ID, grants); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_user_grants_update_failed")
		return
	}
	user, err := h.dbUsers.FindByID(r.Context(), user.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_user_lookup_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type:         service.EventDatabaseUserUpdated,
		AccountID:    accountID,
		DatabaseUser: user,
	})
	h.audit.Log(r, models.AuditUpdate, "database_user", user.ID.String(), map[string]string{
		"username": user.Username,
		"field":    "grants",
	})
	httputil.RespondJSON(w, http.StatusOK, user)
}

func (h *Handler) RotateDatabaseUserPassword(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	user, ok := h.loadOwnedDatabaseUser(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		Password string `json:"password,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	password := strings.TrimSpace(req.Password)
	generated := false
	if password == "" {
		pw, err := generateDBPassword()
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "password_generate_failed")
			return
		}
		password = pw
		generated = true
	}
	if err := h.dbUsers.Touch(r.Context(), user.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_user_password_update_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type:                 service.EventDatabaseUserUpdated,
		AccountID:            accountID,
		DatabaseUser:         user,
		DatabaseUserPassword: password,
	})
	h.audit.Log(r, models.AuditUpdate, "database_user", user.ID.String(), map[string]string{
		"username": user.Username,
		"field":    "password",
	})
	resp := databaseUserPasswordResponse{User: user}
	if generated {
		resp.Password = password
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}

func (h *Handler) DeleteDatabaseUser(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	user, ok := h.loadOwnedDatabaseUser(w, r, accountID)
	if !ok {
		return
	}
	if err := h.dbUsers.Delete(r.Context(), user.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_user_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type:         service.EventDatabaseUserDeleted,
		AccountID:    accountID,
		DatabaseUser: user,
	})
	h.audit.Log(r, models.AuditDelete, "database_user", user.ID.String(), map[string]string{
		"username": user.Username,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) loadOwnedDatabaseUser(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (*models.DatabaseUser, bool) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_database_user_id")
		return nil, false
	}
	user, err := h.dbUsers.FindByID(r.Context(), userID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "database_user_lookup_failed")
		return nil, false
	}
	if user == nil || user.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "database_user_not_found")
		return nil, false
	}
	return user, true
}

func normalizeDBPrivileges(raw []string) ([]string, error) {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		privilege := strings.ToUpper(strings.TrimSpace(item))
		if privilege == "" {
			continue
		}
		if !supportedDBPrivileges[privilege] {
			return nil, fmt.Errorf("unsupported_database_privilege")
		}
		if privilege == "ALL" {
			return []string{"ALL"}, nil
		}
		if _, ok := seen[privilege]; ok {
			continue
		}
		seen[privilege] = struct{}{}
		out = append(out, privilege)
	}
	sort.Strings(out)
	return out, nil
}

// generateDBPassword produces a 24-hex-character password. 24 hex =
// 96 bits of entropy, plenty for a credential that only the agent's
// secret store persists and that can be rotated at will.
func generateDBPassword() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
