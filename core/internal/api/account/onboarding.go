package account

import (
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type onboardingStep struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Complete bool   `json:"complete"`
	Href     string `json:"href"`
}

func (h *Handler) GetOnboarding(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	state, err := h.onboarding.Find(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "onboarding_lookup_failed")
		return
	}
	domains, _ := h.domains.ListByAccount(r.Context(), accountID)
	static := account.Kind == models.KindStatic

	hasDomain := len(domains) > 0
	hasDNS := false
	hasSSL := false
	for _, domain := range domains {
		if static && domain.Type == models.DomainTypeParked {
			continue
		}
		if domain.SSLEnabled {
			hasSSL = true
		}
		if static {
			continue
		}
		if zone, err := h.dnsZones.FindByDomainID(r.Context(), domain.ID); err == nil && zone != nil {
			hasDNS = true
		}
	}
	steps := []onboardingStep{{Key: "domain", Label: "Primary domain", Complete: hasDomain, Href: "/domains/new"}}
	if !static {
		emails, _ := h.emails.ListByAccount(r.Context(), accountID)
		databases, _ := h.databases.ListByAccount(r.Context(), accountID)
		hasRuntime := account.RuntimeName != "" && account.RuntimeVersion != ""
		steps = append(steps, []onboardingStep{
			{Key: "dns", Label: "DNS zone", Complete: hasDNS, Href: "/domains"},
			{Key: "mailbox", Label: "First mailbox", Complete: len(emails) > 0, Href: "/email"},
			{Key: "database", Label: "First database", Complete: len(databases) > 0, Href: "/databases"},
			{Key: "runtime", Label: "App runtime", Complete: hasRuntime, Href: "/runtime"},
		}...)
	}
	steps = append(steps, onboardingStep{Key: "ssl", Label: "SSL", Complete: hasSSL, Href: "/domains"})
	completed := true
	for _, step := range steps {
		if !step.Complete {
			completed = false
			break
		}
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"state":     state,
		"steps":     steps,
		"completed": completed || (state != nil && state.CompletedAt != nil),
		"skipped":   state != nil && state.SkippedAt != nil,
	})
}

func (h *Handler) SkipOnboarding(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if err := h.onboarding.Skip(r.Context(), accountID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "onboarding_skip_failed")
		return
	}
	h.GetOnboarding(w, r)
}

func (h *Handler) ResumeOnboarding(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if err := h.onboarding.Resume(r.Context(), accountID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "onboarding_resume_failed")
		return
	}
	h.GetOnboarding(w, r)
}

func (h *Handler) CompleteOnboarding(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	if err := h.onboarding.Complete(r.Context(), accountID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "onboarding_complete_failed")
		return
	}
	h.GetOnboarding(w, r)
}
