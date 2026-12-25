package account

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	gitCloneRPCTimeout = 6 * time.Minute
	gitQuickRPCTimeout = 45 * time.Second
)

// ListGitRepositories returns the account's stored repositories.
func (h *Handler) ListGitRepositories(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	repos, err := h.gitRepos.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, repos)
}

// CreateGitRepository clones or initialises a repo on the tenant's node,
// then persists the metadata.
func (h *Handler) CreateGitRepository(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_unavailable")
		return
	}
	var req struct {
		Name       string `json:"name"`
		RepoPath   string `json:"repo_path"`
		CloneURL   string `json:"clone_url"`
		DeployPath string `json:"deploy_path"`
		Branch     string `json:"branch"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if !models.ValidGitRepoName(req.Name) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_name")
		return
	}
	if !models.ValidGitRelativePath(req.RepoPath) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_repo_path")
		return
	}
	if models.GitCloneURLUsesGitProtocol(req.CloneURL) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_clone_url_https_required")
		return
	}
	if !models.ValidGitCloneURL(req.CloneURL) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_clone_url")
		return
	}
	if !models.ValidGitBranch(req.Branch) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_branch")
		return
	}
	if req.DeployPath != "" && !models.ValidGitRelativePath(req.DeployPath) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_deploy_path")
		return
	}

	existing, err := h.gitRepos.FindByAccountPath(r.Context(), accountID, req.RepoPath)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_lookup_failed")
		return
	}
	if existing != nil {
		httputil.RespondError(w, http.StatusConflict, "git_repo_path_in_use")
		return
	}

	nodeID, ok := h.gitNodeID(w, r, accountID)
	if !ok {
		return
	}

	g := &models.GitRepository{
		AccountID:  accountID,
		Name:       req.Name,
		RepoPath:   req.RepoPath,
		CloneURL:   req.CloneURL,
		DeployPath: req.DeployPath,
	}
	failureStatus, failureCode := http.StatusInternalServerError, "git_save_failed"
	err = h.limits.WithAccountLock(r.Context(), accountID, func(tx *sql.Tx, _ *models.Account) error {
		gitRepos := repo.NewGitRepositoryRepo(tx)
		count, err := gitRepos.CountByAccount(r.Context(), accountID)
		if err != nil {
			failureCode = "git_count_failed"
			return err
		}
		if count >= models.GitMaxPerAccount {
			failureStatus, failureCode = http.StatusUnprocessableEntity, "git_limit_reached"
			return errors.New("git repository limit reached")
		}
		return gitRepos.Create(r.Context(), g)
	})
	if err != nil {
		if isUniqueViolation(err) {
			failureStatus, failureCode = http.StatusConflict, "git_repo_path_in_use"
		}
		httputil.RespondError(w, failureStatus, failureCode)
		return
	}

	client, err := h.applyPusher.GitClient(r.Context(), nodeID)
	if err != nil {
		if !h.deleteReservedGitRepository(w, r, g) {
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "agent_dial_failed")
		return
	}
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(r.Context(), gitCloneRPCTimeout)
	defer cancel()
	resp, err := client.CreateGitRepository(ctx, &agentv1.CreateRepositoryRequest{
		TenantId: accountID.String(),
		RepoPath: req.RepoPath,
		CloneUrl: req.CloneURL,
		Branch:   req.Branch,
	})
	if err != nil {
		if !h.deleteReservedGitRepository(w, r, g) {
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "git_agent_error")
		return
	}
	if !resp.GetSuccess() {
		if !h.deleteReservedGitRepository(w, r, g) {
			return
		}
		respondGitFailure(w, r, accountID, "git_create_failed", resp.GetMessage())
		return
	}
	if err := h.persistGitStatus(r, g, resp.GetRepository()); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_status_save_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "git_repository", g.ID.String(), map[string]string{
		"name": g.Name, "repo_path": g.RepoPath,
	})
	httputil.RespondJSON(w, http.StatusCreated, g)
}

// Remote URLs can change on disk, and parse errors echo malformed URLs before
// the agent can reject credentials. Hide whole URLs, including query and path
// tokens, without requiring them to parse successfully.
var gitDiagnosticURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s'"<>()]+`)

func respondGitFailure(w http.ResponseWriter, r *http.Request, accountID uuid.UUID, code, message string) {
	message = gitDiagnosticURL.ReplaceAllString(message, "[redacted URL]")
	slog.WarnContext(r.Context(), "git: agent reported failure", "code", code, "account_id", accountID, "message", message) // #nosec G706 -- slog structured fields escape values; no concatenation into the log line
	httputil.RespondErrorDetail(w, http.StatusUnprocessableEntity, code, message)
}

func (h *Handler) deleteReservedGitRepository(w http.ResponseWriter, r *http.Request, g *models.GitRepository) bool {
	if err := h.gitRepos.Delete(r.Context(), g.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_create_cleanup_failed")
		return false
	}
	return true
}

// PullGitRepository fast-forwards a repo on the tenant's node.
func (h *Handler) PullGitRepository(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	repoRow, ok := h.gitRepoFromParam(w, r, accountID)
	if !ok {
		return
	}
	client, _, ok := h.gitClientForAccount(w, r, accountID)
	if !ok {
		return
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(r.Context(), gitCloneRPCTimeout)
	defer cancel()
	resp, err := client.PullGitRepository(ctx, &agentv1.PullRepositoryRequest{
		TenantId: accountID.String(), RepoPath: repoRow.RepoPath,
	})
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "git_agent_error")
		return
	}
	if !resp.GetSuccess() {
		// The clone URL is creation metadata, not the current remote. The
		// agent supplies no structured failure reason, so do not infer one.
		respondGitFailure(w, r, accountID, "git_pull_failed", resp.GetMessage())
		return
	}
	if err := h.persistGitStatus(r, repoRow, resp.GetRepository()); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_status_save_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, repoRow)
}

// DeployGitRepository checks out the working tree into the deploy path.
func (h *Handler) DeployGitRepository(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	repoRow, ok := h.gitRepoFromParam(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		DeployPath string `json:"deploy_path"`
		Branch     string `json:"branch"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	deployPath := req.DeployPath
	if deployPath == "" {
		deployPath = repoRow.DeployPath
	}
	if !models.ValidGitRelativePath(deployPath) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_deploy_path")
		return
	}
	if !models.ValidGitBranch(req.Branch) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "git_invalid_branch")
		return
	}
	client, _, ok := h.gitClientForAccount(w, r, accountID)
	if !ok {
		return
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(r.Context(), gitQuickRPCTimeout)
	defer cancel()
	resp, err := client.DeployGitRepository(ctx, &agentv1.DeployRepositoryRequest{
		TenantId: accountID.String(), RepoPath: repoRow.RepoPath, DeployPath: deployPath, Branch: req.Branch,
	})
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "git_agent_error")
		return
	}
	if !resp.GetSuccess() {
		respondGitFailure(w, r, accountID, "git_deploy_failed", resp.GetMessage())
		return
	}
	if deployPath != repoRow.DeployPath {
		if err := h.gitRepos.SetDeployPath(r.Context(), repoRow.ID, deployPath); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "git_deploy_path_save_failed")
			return
		}
		repoRow.DeployPath = deployPath
	}
	if err := h.persistGitStatus(r, repoRow, resp.GetRepository()); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_status_save_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "git_repository", repoRow.ID.String(), map[string]string{
		"action": "deploy", "deploy_path": deployPath,
	})
	httputil.RespondJSON(w, http.StatusOK, repoRow)
}

// DeleteGitRepository removes the repo on the node and the stored row.
func (h *Handler) DeleteGitRepository(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	repoRow, ok := h.gitRepoFromParam(w, r, accountID)
	if !ok {
		return
	}
	client, _, ok := h.gitClientForAccount(w, r, accountID)
	if !ok {
		return
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(r.Context(), gitQuickRPCTimeout)
	defer cancel()
	resp, err := client.DeleteGitRepository(ctx, &agentv1.DeleteRepositoryRequest{
		TenantId: accountID.String(), RepoPath: repoRow.RepoPath,
	})
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "git_agent_error")
		return
	}
	if !resp.GetSuccess() {
		respondGitFailure(w, r, accountID, "git_delete_failed", resp.GetMessage())
		return
	}
	if err := h.gitRepos.Delete(r.Context(), repoRow.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_delete_row_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "git_repository", repoRow.ID.String(), map[string]string{"name": repoRow.Name})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// gitRepoFromParam resolves and account-scopes the {repoID} path param.
func (h *Handler) gitRepoFromParam(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (*models.GitRepository, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "repoID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_git_repo_id")
		return nil, false
	}
	g, err := h.gitRepos.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "git_lookup_failed")
		return nil, false
	}
	if g == nil || g.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "git_repo_not_found")
		return nil, false
	}
	return g, true
}

// gitNodeID resolves the account's node id, writing the error response
// itself on failure.
func (h *Handler) gitNodeID(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (uuid.UUID, bool) {
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return uuid.Nil, false
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusConflict, "account_not_placed")
		return uuid.Nil, false
	}
	return *account.NodeID, true
}

// gitClientForAccount resolves the node and dials it. The caller closes
// the returned client.
func (h *Handler) gitClientForAccount(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (gitRPCClient, uuid.UUID, bool) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_unavailable")
		return nil, uuid.Nil, false
	}
	nodeID, ok := h.gitNodeID(w, r, accountID)
	if !ok {
		return nil, uuid.Nil, false
	}
	client, err := h.applyPusher.GitClient(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "agent_dial_failed")
		return nil, uuid.Nil, false
	}
	return client, nodeID, true
}

func (h *Handler) persistGitStatus(r *http.Request, g *models.GitRepository, info *agentv1.GitRepositoryInfo) error {
	if info == nil {
		return nil
	}
	at := parseGitTime(info.GetLastCommitAt())
	if err := h.gitRepos.UpdateStatus(r.Context(), g.ID, info.GetCurrentBranch(), info.GetLastCommit(), info.GetLastCommitMessage(), at); err != nil {
		return err
	}
	g.DefaultBranch = info.GetCurrentBranch()
	g.LastCommit = info.GetLastCommit()
	g.LastCommitMessage = info.GetLastCommitMessage()
	g.LastCommitAt = at
	return nil
}

func parseGitTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return &t
}

// gitRPCClient is the subset of the agent client the git handlers use.
// Narrowed to an interface so the handler is testable with a fake.
type gitRPCClient interface {
	CreateGitRepository(ctx context.Context, req *agentv1.CreateRepositoryRequest) (*agentv1.GitRepositoryResponse, error)
	PullGitRepository(ctx context.Context, req *agentv1.PullRepositoryRequest) (*agentv1.GitRepositoryResponse, error)
	DeployGitRepository(ctx context.Context, req *agentv1.DeployRepositoryRequest) (*agentv1.GitRepositoryResponse, error)
	DeleteGitRepository(ctx context.Context, req *agentv1.DeleteRepositoryRequest) (*agentv1.DeleteRepositoryResponse, error)
	Close() error
}
