package account

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Two maximum-sized selector lists fit below this cap. Bounding the
// decoder keeps rejected account requests from allocating without limit.
const maxMailSpamPolicyRequestBytes = 192 * 1024

type mailSpamPolicyResponse struct {
	SpamFilterMode     string   `json:"spam_filter_mode"`
	SpamSubjectPrefix  string   `json:"spam_subject_prefix"`
	SpamAllowlist      []string `json:"spam_allowlist"`
	SpamBlocklist      []string `json:"spam_blocklist"`
	SpamScoreThreshold float64  `json:"spam_score_threshold"`
}

type updateMailSpamPolicyRequest struct {
	SpamFilterMode     string   `json:"spam_filter_mode"`
	SpamSubjectPrefix  string   `json:"spam_subject_prefix"`
	SpamAllowlist      []string `json:"spam_allowlist"`
	SpamBlocklist      []string `json:"spam_blocklist"`
	SpamScoreThreshold float64  `json:"spam_score_threshold"`
}

func (h *Handler) GetMailSpamPolicy(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "mail_spam_policy_load_failed")
		return
	}
	if account == nil || account.Status == models.StatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, mailSpamPolicyResponse{
		SpamFilterMode:     service.NormalizeSpamFilterMode(account.SpamFilterMode),
		SpamSubjectPrefix:  service.NormalizeSpamSubjectPrefix(account.SpamSubjectPrefix),
		SpamAllowlist:      service.NormalizeSpamSenderList(account.SpamAllowlist),
		SpamBlocklist:      service.NormalizeSpamSenderList(account.SpamBlocklist),
		SpamScoreThreshold: service.NormalizeSpamScoreThreshold(account.SpamScoreThreshold),
	})
}

func (h *Handler) UpdateMailSpamPolicy(w http.ResponseWriter, r *http.Request) {
	var req updateMailSpamPolicyRequest
	if !decodeMailSpamPolicyRequest(w, r, &req) {
		return
	}
	policy, errCode := normalizeMailSpamPolicyRequest(req)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	if _, err := h.accountSvc.EditAccount(r.Context(), accountID, func(accounts *repo.AccountRepo, account *models.Account) error {
		return accounts.UpdateSpamPolicy(r.Context(), account.ID, policy.SpamFilterMode, policy.SpamSubjectPrefix,
			policy.SpamAllowlist, policy.SpamBlocklist, policy.SpamScoreThreshold)
	}); err != nil {
		respondAccountEditError(w, err, "mail_spam_policy_update_failed")
		return
	}
	if h.audit != nil {
		h.audit.Log(r, models.AuditUpdate, "mail_spam_policy", accountID.String(), map[string]string{
			"mode":            policy.SpamFilterMode,
			"allowlist_count": strconv.Itoa(len(policy.SpamAllowlist)),
			"blocklist_count": strconv.Itoa(len(policy.SpamBlocklist)),
			"score_threshold": strconv.FormatFloat(policy.SpamScoreThreshold, 'f', -1, 64),
		})
	}
	httputil.RespondJSON(w, http.StatusOK, policy)
}

func decodeMailSpamPolicyRequest(w http.ResponseWriter, r *http.Request, dst *updateMailSpamPolicyRequest) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxMailSpamPolicyRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		respondMailSpamPolicyDecodeError(w, err)
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		respondMailSpamPolicyDecodeError(w, err)
		return false
	}
	return true
}

func respondMailSpamPolicyDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
		return
	}
	httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
}

func normalizeMailSpamPolicyRequest(req updateMailSpamPolicyRequest) (mailSpamPolicyResponse, string) {
	mode, ok := parseSpamFilterMode(req.SpamFilterMode)
	if !ok {
		return mailSpamPolicyResponse{}, "invalid_spam_filter_mode"
	}
	policy := mailSpamPolicyResponse{
		SpamFilterMode:     mode,
		SpamSubjectPrefix:  service.NormalizeSpamSubjectPrefix(req.SpamSubjectPrefix),
		SpamAllowlist:      service.NormalizeSpamSenderList(req.SpamAllowlist),
		SpamBlocklist:      service.NormalizeSpamSenderList(req.SpamBlocklist),
		SpamScoreThreshold: req.SpamScoreThreshold,
	}
	if len(policy.SpamAllowlist) > service.MaxSpamSenderListEntries ||
		len(policy.SpamBlocklist) > service.MaxSpamSenderListEntries {
		return mailSpamPolicyResponse{}, "spam_list_too_large"
	}
	for _, list := range [][]string{policy.SpamAllowlist, policy.SpamBlocklist} {
		for _, sender := range list {
			if !service.ValidSpamSenderSelector(sender) {
				return mailSpamPolicyResponse{}, "invalid_spam_sender"
			}
		}
	}
	if !service.ValidSpamScoreThreshold(policy.SpamScoreThreshold) {
		return mailSpamPolicyResponse{}, "invalid_spam_score_threshold"
	}
	return policy, ""
}

func parseSpamFilterMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", models.SpamFilterModeStandard:
		return models.SpamFilterModeStandard, true
	case models.SpamFilterModeStrict:
		return models.SpamFilterModeStrict, true
	case models.SpamFilterModeRelaxed:
		return models.SpamFilterModeRelaxed, true
	default:
		return "", false
	}
}
