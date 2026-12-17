package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Reasons a hostname cannot become a hosted domain or subdomain. Each
// message is the error code the API returns.
var (
	ErrDomainNameInvalid       = errors.New("invalid_domain_name")
	ErrDomainNameReserved      = errors.New("reserved_domain_name")
	ErrDomainNameTooLong       = domainname.ErrTooLong
	ErrDomainNameTaken         = domainname.ErrTaken
	ErrDomainNameForeignParent = domainname.ErrForeignOwner
)

// DomainNamePolicy decides which hostnames a tenant may host. Every path
// that creates a domain or subdomain goes through it, because web, DNS
// and SSL all act on the name as soon as the row exists: a name the
// panel or a node answers to, or a name under another tenant's domain,
// would let one account take over traffic meant for someone else.
type DomainNamePolicy struct {
	domains    *repo.DomainRepo
	siteRules  *repo.DomainSiteRuleRepo
	nodes      *repo.NodeRepo
	whitelabel *repo.WhitelabelRepo
	panelHosts []string
}

// NewDomainNamePolicy builds the policy. panelHosts are the panel's own
// public hostnames (config.Config.PanelHostnames), already canonical.
// Node hostnames and resellers' branded panel hostnames are read from
// the database on every check, so they are always current.
func NewDomainNamePolicy(db *sql.DB, panelHosts []string) *DomainNamePolicy {
	return &DomainNamePolicy{
		domains:    repo.NewDomainRepo(db),
		siteRules:  repo.NewDomainSiteRuleRepo(db),
		nodes:      repo.NewNodeRepo(db),
		whitelabel: repo.NewWhitelabelRepo(db),
		panelHosts: panelHosts,
	}
}

// CheckNewDomain canonicalises raw (see domainname.Normalize) and
// reports whether accountID may add it as a domain. accountID is
// uuid.Nil for the main domain of an account that does not exist yet.
// A domain is also a zone, so it must fit domainname.MaxZoneNameLength.
// It returns the canonical name to store.
func (p *DomainNamePolicy) CheckNewDomain(ctx context.Context, accountID uuid.UUID, raw string) (string, error) {
	name, err := p.Validate(ctx, raw)
	if err != nil {
		return "", err
	}
	if err := domainname.CheckZoneName(name); err != nil {
		return "", err
	}
	if err := p.CheckAvailable(ctx, accountID, name); err != nil {
		return "", err
	}
	return name, nil
}

// Validate canonicalises raw and refuses a name that is not a valid
// hostname, sits under a special-use TLD, is a public suffix, or belongs
// to the panel: its public hostnames, a reseller's branded panel
// hostname, a node's hostname, or any name under one of those.
func (p *DomainNamePolicy) Validate(ctx context.Context, raw string) (string, error) {
	name, err := domainname.Normalize(raw)
	switch {
	case errors.Is(err, domainname.ErrReserved):
		return "", fmt.Errorf("%w: %v", ErrDomainNameReserved, err)
	case err != nil:
		return "", fmt.Errorf("%w: %v", ErrDomainNameInvalid, err)
	}
	// Every registrant under a public suffix such as co.uk or github.io
	// shares it: one account holding it would block all names below it.
	// Unlisted TLDs fall to a one-label suffix, never a whole name.
	if suffix, _ := publicsuffix.PublicSuffix(name); suffix == name {
		return "", fmt.Errorf("%w: %s is a public suffix", ErrDomainNameReserved, name)
	}
	if err := p.checkPanelHosts(ctx, name); err != nil {
		return "", err
	}
	return name, nil
}

// CheckAvailable reports whether accountID may host the canonical name:
// no account hosts it already as a domain or as a subdomain, no other
// account hosts a parent or child of the name, and it is not the www name
// a domain with a preferred name already serves.
func (p *DomainNamePolicy) CheckAvailable(ctx context.Context, accountID uuid.UUID, name string) error {
	if err := p.domains.CheckNameAvailable(ctx, accountID, name); err != nil {
		return err
	}
	taken, err := p.siteRules.CanonicalNameTaken(ctx, name)
	if err != nil {
		return fmt.Errorf("look up preferred names: %w", err)
	}
	if taken {
		return fmt.Errorf("%w: %s is served by its parent domain", ErrDomainNameTaken, name)
	}
	return nil
}

// CheckNewSubdomain reports whether accountID may add prefix under
// parent. Legacy parents predate validation, so the entire name must be
// checked, including syntax and special-use suffixes.
func (p *DomainNamePolicy) CheckNewSubdomain(ctx context.Context, accountID uuid.UUID, prefix string, parent *models.Domain) error {
	fqdn, err := p.Validate(ctx, prefix+"."+strings.TrimSpace(parent.Name))
	if err != nil {
		return err
	}
	return p.CheckAvailable(ctx, accountID, fqdn)
}

func (p *DomainNamePolicy) checkPanelHosts(ctx context.Context, name string) error {
	if domainname.Covers(p.panelHosts, name) {
		return fmt.Errorf("%w: %s is a panel hostname", ErrDomainNameReserved, name)
	}
	covering := append([]string{name}, domainname.Ancestors(name)...)
	node, err := p.nodes.HostnameIn(ctx, covering)
	if err != nil {
		return fmt.Errorf("look up node hostnames: %w", err)
	}
	if node {
		return fmt.Errorf("%w: %s is a node hostname", ErrDomainNameReserved, name)
	}
	brand, err := p.whitelabel.ClientHostnameIn(ctx, covering)
	if err != nil {
		return fmt.Errorf("look up branded panel hostnames: %w", err)
	}
	if brand {
		return fmt.Errorf("%w: %s is a branded panel hostname", ErrDomainNameReserved, name)
	}
	return nil
}

// CheckForeignParents refuses names overlapping a foreign domain, whether
// the new name is a child or a parent. With uuid.Nil every existing account
// counts as another one.
func (p *DomainNamePolicy) CheckForeignParents(ctx context.Context, accountID uuid.UUID, name string) error {
	return p.domains.CheckNameOwnership(ctx, accountID, name)
}

// DomainNameErrorResponse maps a DomainNamePolicy error to the HTTP
// status and error code the API answers with. An error that is not a
// policy refusal is a lookup failure: 500.
func DomainNameErrorResponse(err error) (int, string) {
	for _, refusal := range []struct {
		err    error
		status int
	}{
		{ErrDomainNameInvalid, http.StatusUnprocessableEntity},
		{ErrDomainNameReserved, http.StatusUnprocessableEntity},
		{ErrDomainNameTooLong, http.StatusUnprocessableEntity},
		{ErrDomainNameTaken, http.StatusConflict},
		{ErrDomainNameForeignParent, http.StatusConflict},
	} {
		if errors.Is(err, refusal.err) {
			return refusal.status, refusal.err.Error()
		}
	}
	return http.StatusInternalServerError, "domain_lookup_failed"
}
