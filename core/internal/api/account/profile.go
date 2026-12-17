package account

import (
	"context"
	"math"
	"net/http"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	quotaWarningThreshold  = 80.0
	quotaCriticalThreshold = 95.0
)

type quotaWarning struct {
	Resource string  `json:"resource"`
	UsedMB   int64   `json:"used_mb"`
	LimitMB  int64   `json:"limit_mb"`
	Percent  float64 `json:"percent"`
	Level    string  `json:"level"`
}

type quotaUsage struct {
	Used      int64   `json:"used"`
	Limit     int64   `json:"limit"`
	Unlimited bool    `json:"unlimited"`
	Percent   float64 `json:"percent"`
}

type resourceCounts struct {
	Domains         int
	Subdomains      int
	EmailAccounts   int
	EmailForwarders int
	Databases       int
	DatabaseUsers   int
	ParkedDomains   int
}

type quotaSummary struct {
	Disk            quotaUsage `json:"disk"`
	Bandwidth       quotaUsage `json:"bandwidth"`
	Domains         quotaUsage `json:"domains"`
	Subdomains      quotaUsage `json:"subdomains"`
	EmailAccounts   quotaUsage `json:"email_accounts"`
	EmailForwarders quotaUsage `json:"email_forwarders"`
	Databases       quotaUsage `json:"databases"`
	DatabaseUsers   quotaUsage `json:"database_users"`
	ParkedDomains   quotaUsage `json:"parked_domains"`
	Redis           quotaUsage `json:"redis"`
}

// GetProfile returns the authenticated user's profile.
// @Summary Get profile
// @Tags Account
// @Security BearerAuth
// @Success 200 {object} httputil.JSONResponse
// @Router /account/profile [get]
func (h *Handler) GetProfile(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, struct {
		*models.User
		Kind models.AccountKind `json:"kind,omitzero"`
	}{user, models.AccountKind(mw.AccountKindFromCtx(r.Context()))})
}

// UpdateProfile updates the authenticated user's profile. Changing the
// login email or password needs the current password; see
// OwnProfileUpdater.
// @Summary Update profile
// @Tags Account
// @Security BearerAuth
// @Accept json
// @Success 200 {object} httputil.JSONResponse
// @Failure 403 {object} httputil.JSONResponse
// @Failure 422 {object} httputil.JSONResponse
// @Router /account/profile [put]
func (h *Handler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	NewOwnProfileUpdater(h.users, h.redis, h.audit).ServeHTTP(w, r)
}

// GetUsage returns the account's resource usage vs plan limits.
// @Summary Get usage
// @Tags Account
// @Security BearerAuth
// @Success 200 {object} httputil.JSONResponse
// @Router /account/usage [get]
func (h *Handler) GetUsage(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}

	counts, err := h.usageResourceCounts(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "usage_counts_failed")
		return
	}

	if account.Kind == models.KindStatic {
		counts.Domains -= counts.ParkedDomains
	}
	// Resolve plan limits
	var plan *models.Plan
	if account.PlanID != nil {
		plan, _ = h.plans.FindByID(r.Context(), *account.PlanID)
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"account":             account,
		"plan":                plan,
		"domain_count":        counts.Domains,
		"subdomain_count":     counts.Subdomains,
		"email_count":         counts.EmailAccounts,
		"forwarder_count":     counts.EmailForwarders,
		"database_count":      counts.Databases,
		"db_user_count":       counts.DatabaseUsers,
		"parked_domain_count": counts.ParkedDomains,
		"redis_used_mb":       account.RedisUsedMB,
		"quota_summary":       buildQuotaSummary(account, plan, counts),
		"quota_warnings":      quotaWarnings(account, plan),
	})
}

func (h *Handler) usageResourceCounts(ctx context.Context, accountID uuid.UUID) (resourceCounts, error) {
	var counts resourceCounts
	// Mailboxes and subdomains count only under a live domain, as in the
	// plan-limit counts.
	err := h.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM domains WHERE account_id=$1 AND status!='deleted'),
			(SELECT COUNT(*) FROM subdomains s JOIN domains d ON d.id = s.domain_id
			  WHERE s.account_id=$1 AND s.status!='deleted' AND d.status!='deleted'),
			(SELECT COUNT(*) FROM email_accounts e JOIN domains d ON d.id = e.domain_id
			  WHERE e.account_id=$1 AND e.status!='deleted' AND d.status!='deleted'),
			(SELECT COUNT(*) FROM email_forwarders WHERE account_id=$1),
			(SELECT COUNT(*) FROM databases WHERE account_id=$1),
			(SELECT COUNT(*) FROM database_users WHERE account_id=$1),
			(SELECT COUNT(*) FROM domains WHERE account_id=$1 AND type='parked' AND status!='deleted')
	`, accountID).Scan(
		&counts.Domains,
		&counts.Subdomains,
		&counts.EmailAccounts,
		&counts.EmailForwarders,
		&counts.Databases,
		&counts.DatabaseUsers,
		&counts.ParkedDomains,
	)
	return counts, err
}

func buildQuotaSummary(account *models.Account, plan *models.Plan, counts resourceCounts) quotaSummary {
	if account == nil {
		return quotaSummary{}
	}
	return quotaSummary{
		Disk:            buildQuotaUsage(account.DiskUsedMB, effectiveDiskLimit(account, plan)),
		Bandwidth:       buildQuotaUsage(account.BandwidthUsedMB, effectiveBandwidthLimit(account, plan)),
		Domains:         buildQuotaUsage(int64(counts.Domains), effectiveDomainLimit(account, plan)),
		Subdomains:      buildQuotaUsage(int64(counts.Subdomains), effectiveSubdomainLimit(account, plan)),
		EmailAccounts:   buildQuotaUsage(int64(counts.EmailAccounts), effectiveEmailAccountLimit(account, plan)),
		EmailForwarders: buildQuotaUsage(int64(counts.EmailForwarders), planIntLimit(plan, func(p *models.Plan) int { return p.MaxEmailForwarders })),
		Databases:       buildQuotaUsage(int64(counts.Databases), effectiveDatabaseLimit(account, plan)),
		DatabaseUsers:   buildQuotaUsage(int64(counts.DatabaseUsers), planIntLimit(plan, func(p *models.Plan) int { return p.MaxDatabaseUsers })),
		ParkedDomains:   buildQuotaUsage(int64(counts.ParkedDomains), planIntLimit(plan, func(p *models.Plan) int { return p.MaxParkedDomains })),
		Redis:           buildQuotaUsage(account.RedisUsedMB, effectiveRedisLimit(account, plan)),
	}
}

func buildQuotaUsage(used, limit int64) quotaUsage {
	if used < 0 {
		used = 0
	}
	out := quotaUsage{
		Used:      used,
		Limit:     limit,
		Unlimited: limit <= 0,
	}
	if limit > 0 {
		out.Percent = roundPercent(float64(used) * 100 / float64(limit))
	}
	return out
}

func quotaWarnings(account *models.Account, plan *models.Plan) []quotaWarning {
	if account == nil {
		return nil
	}
	var out []quotaWarning
	if w, ok := quotaWarningFor("disk", account.DiskUsedMB, effectiveDiskLimit(account, plan)); ok {
		out = append(out, w)
	}
	if w, ok := quotaWarningFor("bandwidth", account.BandwidthUsedMB, effectiveBandwidthLimit(account, plan)); ok {
		out = append(out, w)
	}
	return out
}

func quotaWarningFor(resource string, used, limit int64) (quotaWarning, bool) {
	if limit <= 0 || used < 0 {
		return quotaWarning{}, false
	}
	pct := float64(used) * 100 / float64(limit)
	switch {
	case pct >= quotaCriticalThreshold:
		return quotaWarning{Resource: resource, UsedMB: used, LimitMB: limit, Percent: roundPercent(pct), Level: "critical"}, true
	case pct >= quotaWarningThreshold:
		return quotaWarning{Resource: resource, UsedMB: used, LimitMB: limit, Percent: roundPercent(pct), Level: "warning"}, true
	default:
		return quotaWarning{}, false
	}
}

func effectiveDiskLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideDiskSpaceMB != nil {
		return *account.OverrideDiskSpaceMB
	}
	if plan != nil {
		return plan.DiskSpaceMB
	}
	return 0
}

func effectiveBandwidthLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideBandwidthMB != nil {
		return *account.OverrideBandwidthMB
	}
	if plan != nil {
		return plan.BandwidthMB
	}
	return 0
}

func effectiveDomainLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideMaxDomains != nil {
		return int64(*account.OverrideMaxDomains)
	}
	return planIntLimit(plan, func(p *models.Plan) int { return p.MaxDomains })
}

func effectiveSubdomainLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideMaxSubdomains != nil {
		return int64(*account.OverrideMaxSubdomains)
	}
	return planIntLimit(plan, func(p *models.Plan) int { return p.MaxSubdomains })
}

func effectiveEmailAccountLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideMaxEmailAccounts != nil {
		return int64(*account.OverrideMaxEmailAccounts)
	}
	return planIntLimit(plan, func(p *models.Plan) int { return p.MaxEmailAccounts })
}

func effectiveDatabaseLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideMaxDatabases != nil {
		return int64(*account.OverrideMaxDatabases)
	}
	return planIntLimit(plan, func(p *models.Plan) int { return p.MaxDatabases })
}

func effectiveRedisLimit(account *models.Account, plan *models.Plan) int64 {
	if account.OverrideRedisMaxMemoryMB != nil {
		return int64(*account.OverrideRedisMaxMemoryMB)
	}
	if plan != nil {
		return int64(plan.RedisMaxMemoryMB)
	}
	return 0
}

func planIntLimit(plan *models.Plan, read func(*models.Plan) int) int64 {
	if plan == nil {
		return 0
	}
	return int64(read(plan))
}

func roundPercent(v float64) float64 {
	return math.Round(v*10) / 10
}
