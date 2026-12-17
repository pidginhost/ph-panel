package cpanel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Action kinds of the .htaccess rules an import creates.
const (
	actionRedirect    = "redirect"
	actionIPRule      = "ip_rule"
	actionSiteRule    = "site_rule"
	actionSiteSetting = "site_setting"
)

// htaccessActionKind is the Action kind an equivalent rule becomes.
func htaccessActionKind(rule *HtaccessRule) string {
	switch rule.Kind {
	case HtaccessRuleRedirect:
		return actionRedirect
	case HtaccessRuleIPDeny:
		return actionIPRule
	case HtaccessRuleCanonicalName:
		return actionSiteSetting
	}
	return actionSiteRule
}

// htaccessActionName names an equivalent rule in the import result.
func htaccessActionName(domain string, rule *HtaccessRule) string {
	switch rule.Kind {
	case HtaccessRuleRedirect:
		return domain + " " + rule.Path
	case HtaccessRuleIPDeny:
		return domain + " " + strings.Join(rule.Hosts, " ")
	case HtaccessRuleHeader:
		return domain + " " + rule.Path + " " + rule.Name
	case HtaccessRuleFrontController:
		return domain + " " + rule.Path
	}
	return domain + " " + rule.Kind
}

// planHtaccessRules lists the rows a dry run's equivalent .htaccess rules
// would become. Only a main or addon domain has its own rules.
func planHtaccessRules(plan *MigrationPlan, res *ImportResult) {
	own := htaccessRuleDomains(plan)
	for _, f := range plan.Htaccess {
		if f.Status != HtaccessEquivalent || f.Rule == nil {
			continue
		}
		name := htaccessActionName(f.Domain, f.Rule)
		if !own[domainKey(f.Domain)] {
			res.record(htaccessActionKind(f.Rule), name, "skip", "not a main or addon domain")
			continue
		}
		res.record(htaccessActionKind(f.Rule), name, "create", f.Rule.Kind)
	}
}

func htaccessRuleDomains(plan *MigrationPlan) map[string]bool {
	own := map[string]bool{domainKey(plan.MainDomain): true}
	for _, d := range plan.Domains {
		if d.Type == DomainMain || d.Type == DomainAddon {
			own[domainKey(d.Name)] = true
		}
	}
	return own
}

// importHtaccessRules creates the panel rows of the equivalent .htaccess
// rules, with the checks the account API applies, and pushes each domain
// it changed once.
func (im *Importer) importHtaccessRules(ctx context.Context, plan *MigrationPlan, accountID uuid.UUID, res *ImportResult, domainIDs map[string]uuid.UUID) {
	own := htaccessRuleDomains(plan)
	changed := map[uuid.UUID]*models.Domain{}
	var order []uuid.UUID
	for _, f := range plan.Htaccess {
		if f.Status != HtaccessEquivalent || f.Rule == nil {
			continue
		}
		kind, name := htaccessActionKind(f.Rule), htaccessActionName(f.Domain, f.Rule)
		key := domainKey(f.Domain)
		id, ok := domainIDs[key]
		if !ok || !own[key] {
			res.record(kind, name, "skip", "not a main or addon domain")
			continue
		}
		domain, status, detail := im.applyHtaccessRule(ctx, accountID, id, key, f.Rule)
		res.record(kind, name, status, detail)
		if status == "create" {
			if changed[id] == nil {
				order = append(order, id)
			}
			changed[id] = domain
		}
	}
	for _, id := range order {
		domain := changed[id]
		im.events.Emit(ctx, service.Event{Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain})
	}
}

// A finding can span several rows. Commit them together so an error
// cannot leave a partial list behind without a domain update.
func (im *Importer) applyHtaccessRule(ctx context.Context, accountID, id uuid.UUID, key string, rule *HtaccessRule) (*models.Domain, string, string) {
	claim := rule.Kind == HtaccessRuleCanonicalName
	if claim {
		if _, err := im.names.Validate(ctx, "www."+key); err != nil {
			if errors.Is(err, service.ErrDomainNameReserved) || errors.Is(err, service.ErrDomainNameInvalid) {
				return nil, "skip", "site_rule_canonical_name_unsupported"
			}
			return nil, "error", err.Error()
		}
	}
	tx, err := im.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "error", err.Error()
	}
	defer tx.Rollback() //nolint:errcheck
	d, err := repo.LockSiteDomain(ctx, tx, accountID, id, claim)
	if err != nil {
		return nil, "error", err.Error()
	}
	if domainKey(d.Name) != key || (d.Type != models.DomainTypeMain && d.Type != models.DomainTypeAddon) {
		return nil, "skip", "not a main or addon domain"
	}
	status, detail := createHtaccessRule(ctx, tx, d, rule)
	if status == "create" {
		if err := tx.Commit(); err != nil {
			return nil, "error", err.Error()
		}
	}
	return d, status, detail
}

func createHtaccessRule(ctx context.Context, tx *sql.Tx, domain *models.Domain, rule *HtaccessRule) (string, string) {
	switch rule.Kind {
	case HtaccessRuleRedirect:
		return createHtaccessRedirect(ctx, tx, domain, rule)
	case HtaccessRuleIPDeny:
		return createHtaccessIPRules(ctx, tx, domain, rule)
	case HtaccessRuleHeader, HtaccessRuleFrontController:
		return createHtaccessSiteRule(ctx, tx, domain, rule)
	case HtaccessRuleCanonicalName:
		return setHtaccessCanonicalName(ctx, tx, domain, rule)
	}
	return "error", "unknown rule " + rule.Kind
}

func createHtaccessRedirect(ctx context.Context, tx *sql.Tx, domain *models.Domain, rule *HtaccessRule) (string, string) {
	if status, _ := redirectStatus(rule.Status, rule.Path, rule.Value); status != HtaccessEquivalent {
		return "error", "invalid fixed redirect"
	}
	redirects := repo.NewDomainRedirectRepo(tx)
	existing, err := redirects.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	for _, e := range existing {
		if e.SourcePath == rule.Path {
			return "skip", "already exists"
		}
	}
	redirect := &models.DomainRedirect{
		AccountID: domain.AccountID, DomainID: domain.ID,
		SourcePath: rule.Path, TargetURL: rule.Value, StatusCode: rule.Status,
	}
	if err := redirects.Create(ctx, redirect); err != nil {
		return "error", err.Error()
	}
	return "create", fmt.Sprintf("%d %s", rule.Status, rule.Value)
}

func createHtaccessIPRules(ctx context.Context, tx *sql.Tx, domain *models.Domain, rule *HtaccessRule) (string, string) {
	ipRules := repo.NewDomainIPRuleRepo(tx)
	existing, err := ipRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	have := map[string]string{}
	for _, e := range existing {
		have[e.CIDR] = e.Action
	}
	var added []string
	for _, host := range rule.Hosts {
		cidr := models.NormalizeIPOrCIDR(host)
		if !models.ValidIPOrCIDR(cidr) {
			return "error", "invalid address " + host
		}
		if action := have[cidr]; action != "" {
			if action != models.DomainIPRuleActionDeny {
				return "skip", "address already allowed"
			}
			continue
		}
		if len(have) >= models.DomainMaxIPRules {
			return "error", "the domain has reached its IP rule limit"
		}
		row := &models.DomainIPRule{AccountID: domain.AccountID, DomainID: domain.ID, CIDR: cidr, Action: models.DomainIPRuleActionDeny}
		if err := ipRules.Create(ctx, row); err != nil {
			return "error", err.Error()
		}
		have[cidr] = models.DomainIPRuleActionDeny
		added = append(added, cidr)
	}
	if len(added) == 0 {
		return "skip", "already exists"
	}
	return "create", "deny " + strings.Join(added, " ")
}

func createHtaccessSiteRule(ctx context.Context, tx *sql.Tx, domain *models.Domain, rule *HtaccessRule) (string, string) {
	row := &models.DomainSiteRule{AccountID: domain.AccountID, DomainID: domain.ID, Path: rule.Path}
	code := models.CheckSiteRulePath(rule.Path)
	if rule.Kind == HtaccessRuleHeader {
		row.Kind, row.Name, row.Value = models.SiteRuleHeader, rule.Name, rule.Value
		if code == "" {
			code = models.CheckSiteHeader(rule.Name, rule.Value)
		}
	} else {
		row.Kind, row.Value = models.SiteRuleFrontController, rule.Value
		row.Path = models.NormalizeFrontControllerPath(rule.Path)
		code = models.CheckFrontController(row.Path, row.Value)
	}
	if code != "" {
		return "error", code
	}
	siteRules := repo.NewDomainSiteRuleRepo(tx)
	existing, err := siteRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	for _, e := range existing {
		if e.Kind == row.Kind && e.Path == row.Path && strings.EqualFold(e.Name, row.Name) {
			return "skip", "already exists"
		}
	}
	if code := models.SiteRuleLimit(existing, row); code != "" {
		return "error", code
	}
	if row.Kind == models.SiteRuleFrontController {
		if code, err := siteRules.FrontControllerConflict(ctx, domain, row.Path); err != nil {
			return "error", err.Error()
		} else if code != "" {
			return "skip", code
		}
	}
	if err := siteRules.Create(ctx, row); err != nil {
		return "error", err.Error()
	}
	if row.Kind == models.SiteRuleHeader {
		return "create", row.Name + ": " + row.Value
	}
	return "create", row.Value
}

// setHtaccessCanonicalName sets the preferred name when the www name is
// free and the domain has no uploaded certificate to cover it.
func setHtaccessCanonicalName(ctx context.Context, tx *sql.Tx, domain *models.Domain, rule *HtaccessRule) (string, string) {
	if rule.Value != models.CanonicalWWW && rule.Value != models.CanonicalApex {
		return "error", "site_rule_invalid_canonical_name"
	}
	if (domain.Type != models.DomainTypeMain && domain.Type != models.DomainTypeAddon) || strings.HasPrefix(strings.ToLower(domain.Name), "www.") {
		return "skip", "site_rule_canonical_name_unsupported"
	}
	siteRules := repo.NewDomainSiteRuleRepo(tx)
	existing, err := siteRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	for _, e := range existing {
		if e.Kind == models.SiteRuleCanonicalName {
			return "skip", "already set to " + e.Value
		}
	}
	if err := repo.NewDomainRepo(tx).CheckNameAvailable(ctx, domain.AccountID, "www."+domain.Name); err != nil {
		if errors.Is(err, service.ErrDomainNameTaken) || errors.Is(err, service.ErrDomainNameForeignParent) {
			return "skip", "site_rule_www_name_taken"
		}
		return "error", err.Error()
	}
	if domain.SSLMode == "custom" {
		return "skip", "cert_does_not_cover_www"
	}
	if err := siteRules.SetSetting(ctx, domain.AccountID, domain.ID, models.SiteRuleCanonicalName, rule.Value); err != nil {
		return "error", err.Error()
	}
	return "create", rule.Value
}
