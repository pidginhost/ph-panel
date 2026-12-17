package cpanel

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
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
	changed := map[uuid.UUID]bool{}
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
		domain, err := im.domains.FindByID(ctx, id)
		if err != nil || domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
			res.record(kind, name, "error", "domain not found")
			continue
		}
		status, detail := im.createHtaccessRule(ctx, domain, f.Rule)
		res.record(kind, name, status, detail)
		if status == "create" && !changed[domain.ID] {
			changed[domain.ID] = true
			order = append(order, domain.ID)
		}
	}
	for _, id := range order {
		domain, err := im.domains.FindByID(ctx, id)
		if err != nil || domain == nil {
			continue
		}
		im.events.Emit(ctx, service.Event{Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain})
	}
}

// createHtaccessRule creates one rule's row and returns the action status
// and detail.
func (im *Importer) createHtaccessRule(ctx context.Context, domain *models.Domain, rule *HtaccessRule) (string, string) {
	switch rule.Kind {
	case HtaccessRuleRedirect:
		return im.createHtaccessRedirect(ctx, domain, rule)
	case HtaccessRuleIPDeny:
		return im.createHtaccessIPRules(ctx, domain, rule)
	case HtaccessRuleHeader, HtaccessRuleFrontController:
		return im.createHtaccessSiteRule(ctx, domain, rule)
	case HtaccessRuleCanonicalName:
		return im.setHtaccessCanonicalName(ctx, domain, rule)
	}
	return "error", "unknown rule " + rule.Kind
}

func (im *Importer) createHtaccessRedirect(ctx context.Context, domain *models.Domain, rule *HtaccessRule) (string, string) {
	existing, err := im.redirects.ListByDomain(ctx, domain.ID)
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
	if err := im.redirects.Create(ctx, redirect); err != nil {
		return "error", err.Error()
	}
	return "create", fmt.Sprintf("%d %s", rule.Status, rule.Value)
}

func (im *Importer) createHtaccessIPRules(ctx context.Context, domain *models.Domain, rule *HtaccessRule) (string, string) {
	existing, err := im.ipRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	have := map[string]bool{}
	for _, e := range existing {
		have[e.CIDR] = true
	}
	var added []string
	for _, host := range rule.Hosts {
		cidr := models.NormalizeIPOrCIDR(host)
		if !models.ValidIPOrCIDR(cidr) {
			return "error", "invalid address " + host
		}
		if have[cidr] {
			continue
		}
		if len(have) >= models.DomainMaxIPRules {
			return "error", "the domain has reached its IP rule limit"
		}
		row := &models.DomainIPRule{AccountID: domain.AccountID, DomainID: domain.ID, CIDR: cidr, Action: models.DomainIPRuleActionDeny}
		if err := im.ipRules.Create(ctx, row); err != nil {
			return "error", err.Error()
		}
		have[cidr] = true
		added = append(added, cidr)
	}
	if len(added) == 0 {
		return "skip", "already exists"
	}
	return "create", "deny " + strings.Join(added, " ")
}

func (im *Importer) createHtaccessSiteRule(ctx context.Context, domain *models.Domain, rule *HtaccessRule) (string, string) {
	row := &models.DomainSiteRule{AccountID: domain.AccountID, DomainID: domain.ID, Path: rule.Path}
	code := models.CheckSiteRulePath(rule.Path)
	if rule.Kind == HtaccessRuleHeader {
		row.Kind, row.Name, row.Value = models.SiteRuleHeader, rule.Name, rule.Value
		if code == "" {
			code = models.CheckSiteHeader(rule.Name, rule.Value)
		}
	} else {
		row.Kind, row.Value = models.SiteRuleFrontController, rule.Value
		code = models.CheckFrontController(rule.Path, rule.Value)
	}
	if code != "" {
		return "error", code
	}
	existing, err := im.siteRules.ListByDomain(ctx, domain.ID)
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
		if code, err := im.frontControllerConflict(ctx, domain, row.Path); err != nil {
			return "error", err.Error()
		} else if code != "" {
			return "skip", code
		}
	}
	if err := im.siteRules.Create(ctx, row); err != nil {
		return "error", err.Error()
	}
	if row.Kind == models.SiteRuleHeader {
		return "create", row.Name + ": " + row.Value
	}
	return "create", row.Value
}

// frontControllerConflict mirrors the account API: no front controller at
// or inside a protected folder, or on a folder with a listing rule.
func (im *Importer) frontControllerConflict(ctx context.Context, domain *models.Domain, path string) (string, error) {
	protected, err := im.protected.ListByDomain(ctx, domain.AccountID, domain.ID)
	if err != nil {
		return "", err
	}
	if models.FrontControllerInsideProtected(path, protected) {
		return "site_rule_overlaps_protected_directory", nil
	}
	indexRules, err := im.dirIndexRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "", err
	}
	for _, r := range indexRules {
		if r.Path == path {
			return "site_rule_overlaps_directory_index_rule", nil
		}
	}
	return "", nil
}

// setHtaccessCanonicalName sets the preferred name when the www name is
// free and the domain has no uploaded certificate to cover it.
func (im *Importer) setHtaccessCanonicalName(ctx context.Context, domain *models.Domain, rule *HtaccessRule) (string, string) {
	if rule.Value != models.CanonicalWWW && rule.Value != models.CanonicalApex {
		return "error", "site_rule_invalid_canonical_name"
	}
	if (domain.Type != models.DomainTypeMain && domain.Type != models.DomainTypeAddon) || strings.HasPrefix(strings.ToLower(domain.Name), "www.") {
		return "skip", "site_rule_canonical_name_unsupported"
	}
	existing, err := im.siteRules.ListByDomain(ctx, domain.ID)
	if err != nil {
		return "error", err.Error()
	}
	for _, e := range existing {
		if e.Kind == models.SiteRuleCanonicalName {
			return "skip", "already set to " + e.Value
		}
	}
	if err := im.domains.CheckNameAvailable(ctx, domain.AccountID, "www."+domain.Name); err != nil {
		if errors.Is(err, service.ErrDomainNameTaken) || errors.Is(err, service.ErrDomainNameForeignParent) {
			return "skip", "site_rule_www_name_taken"
		}
		return "error", err.Error()
	}
	if domain.SSLMode == "custom" {
		return "skip", "cert_does_not_cover_www"
	}
	if err := im.siteRules.SetSetting(ctx, domain.AccountID, domain.ID, models.SiteRuleCanonicalName, rule.Value); err != nil {
		return "error", err.Error()
	}
	return "create", rule.Value
}
