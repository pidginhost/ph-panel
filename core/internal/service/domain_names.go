package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	ErrPublicSuffix            = errors.New("public_suffix")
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
	db         *sql.DB
	domains    *repo.DomainRepo
	nodes      *repo.NodeRepo
	whitelabel *repo.WhitelabelRepo
	panelHosts []string
}

// NewDomainNamePolicy builds the policy. panelHosts are the panel's own
// public hostnames (config.Config.PanelHostnames), already canonical.
// Node hostnames, resellers' branded panel hostnames and the fleet
// nameserver names are read from the database on every check, so they are
// always current.
func NewDomainNamePolicy(db *sql.DB, panelHosts []string) *DomainNamePolicy {
	return &DomainNamePolicy{
		db:         db,
		domains:    repo.NewDomainRepo(db),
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
// hostname, a node's hostname, a fleet nameserver name, or any name under
// one of those.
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
		return "", fmt.Errorf("%w: %s is a public suffix (%w)", ErrPublicSuffix, name, ErrDomainNameReserved)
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
	return p.domains.CheckNameAvailable(ctx, accountID, name)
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
	fleet, err := p.fleetNames(ctx)
	if err != nil {
		return err
	}
	if domainname.Covers(fleet, name) {
		return fmt.Errorf("%w: %s is a fleet nameserver name", ErrDomainNameReserved, name)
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

// fleetNames returns the canonical fleet nameserver names; none while
// they are not configured.
func (p *DomainNamePolicy) fleetNames(ctx context.Context) ([]string, error) {
	fleet, err := loadFleetNameserversTx(ctx, p.db)
	if errors.Is(err, ErrFleetNameserversUnset) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up fleet nameservers: %w", err)
	}
	names := make([]string, 0, len(fleet.Entries))
	for _, e := range fleet.Entries {
		names = append(names, e.Name)
	}
	return domainname.LookupNames(names), nil
}

// OperatorReserved reports whether name is, or is a parent of, a panel
// hostname, a node hostname, a branded panel hostname or a fleet nameserver
// name. A tenant may host such a name, but only the owner can verify that
// it owns it: its delegation or a TXT record in it proves nothing about the
// operator's names below it.
func (p *DomainNamePolicy) OperatorReserved(ctx context.Context, name string) (bool, error) {
	name = domainname.LookupNames([]string{name})[0]
	fleet, err := p.fleetNames(ctx)
	if err != nil {
		return false, err
	}
	for _, host := range append(slices.Clone(p.panelHosts), fleet...) {
		if domainname.Covers([]string{name}, host) {
			return true, nil
		}
	}
	node, err := p.nodes.HostnameCoveredBy(ctx, name)
	if err != nil {
		return false, fmt.Errorf("look up node hostnames: %w", err)
	}
	if node {
		return true, nil
	}
	brand, err := p.whitelabel.ClientHostnameCoveredBy(ctx, name)
	if err != nil {
		return false, fmt.Errorf("look up branded panel hostnames: %w", err)
	}
	return brand, nil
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
		{ErrPublicSuffix, http.StatusUnprocessableEntity},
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
