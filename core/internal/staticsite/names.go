package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var (
	ErrTooManyNames     = errors.New("too_many_names")
	ErrInvalidCanonical = errors.New("invalid_canonical_name")
	ErrNameMissing      = errors.New("site_name_not_found")
)

type SiteNames struct {
	Names     []string `json:"names"`
	Canonical string   `json:"canonical"`
	IPv4      string   `json:"ipv4"`
	IPv6      string   `json:"ipv6"`
}

// WithNamePolicy reserves the panel's own public hostnames as well as node
// and reseller names. The database checks for overlapping ownership on insert.
func (s *Service) WithNamePolicy(policy *service.DomainNamePolicy) *Service {
	s.namePolicy = policy
	return s
}

func (s *Service) Names(ctx context.Context, d *models.Domain) (SiteNames, error) {
	result := SiteNames{Names: []string{}}
	rows, err := s.db.QueryContext(ctx, `
 SELECT s.canonical_name,COALESCE(n.ip_address::text,''),COALESCE(n.ipv6_address,''),COALESCE(p.name,'')
 FROM static_sites s JOIN domains d ON d.id=s.domain_id
 JOIN accounts a ON a.id=d.account_id AND a.kind='static'
 LEFT JOIN nodes n ON n.id=a.node_id
 LEFT JOIN domains p ON p.alias_target_domain_id=d.id AND p.account_id=a.id AND p.type='parked' AND p.status<>'deleted'
 WHERE d.id=$1 AND a.id=$2 AND d.status<>'deleted' ORDER BY p.name`, d.ID, d.AccountID)
	if err != nil {
		return result, fmt.Errorf("read site names: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	found := false
	for rows.Next() {
		var alias string
		if err := rows.Scan(&result.Canonical, &result.IPv4, &result.IPv6, &alias); err != nil {
			return result, fmt.Errorf("scan site names: %w", err)
		}
		found = true
		if alias != "" {
			result.Names = append(result.Names, alias)
		}
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("list site names: %w", err)
	}
	if !found {
		return result, ErrNameMissing
	}
	return result, nil
}

func (s *Service) AddName(ctx context.Context, d *models.Domain, raw string) error {
	name, err := s.namePolicy.CheckNewDomain(ctx, d.AccountID, raw)
	if err != nil {
		return err
	}
	return s.changeNames(ctx, d, func(tx *sql.Tx, site *models.Domain, aliases []models.Domain) error {
		if len(aliases) >= 10 {
			return ErrTooManyNames
		}
		return repo.NewDomainRepo(tx).Create(ctx, &models.Domain{AccountID: site.AccountID, Name: name, Type: models.DomainTypeParked, Status: models.DomainStatusActive, SSLEnabled: site.SSLEnabled, DocumentRoot: site.DocumentRoot, AliasTargetDomainID: &site.ID, MailRouting: models.DomainMailRoutingRemote, MTASTSMode: models.MTASTSModeNone})
	})
}

func (s *Service) RemoveName(ctx context.Context, d *models.Domain, raw string) error {
	name, err := domainname.Normalize(raw)
	if err != nil {
		return ErrNameMissing
	}
	return s.changeNames(ctx, d, func(tx *sql.Tx, site *models.Domain, aliases []models.Domain) error {
		for _, alias := range aliases {
			if alias.Name != name || alias.AccountID != site.AccountID {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE static_sites SET canonical_name=$2 WHERE domain_id=$1 AND canonical_name=$3", site.ID, site.Name, name); err != nil {
				return fmt.Errorf("restore canonical name: %w", err)
			}
			return repo.NewDomainRepo(tx).Delete(ctx, alias.ID)
		}
		return ErrNameMissing
	})
}

func (s *Service) SetCanonical(ctx context.Context, d *models.Domain, raw string) error {
	return s.Configure(ctx, d, nil, &raw)
}

// Configure updates both settings under the site lock. An invalid canonical
// name must leave the routing mode untouched.
func (s *Service) Configure(ctx context.Context, d *models.Domain, mode, canonical *string) error {
	if mode != nil && !validSPAMode(*mode) {
		return ErrInvalidSPAMode
	}
	var name *string
	if canonical != nil {
		normalized := ""
		if *canonical != "" {
			var err error
			normalized, err = domainname.Normalize(*canonical)
			if err != nil {
				return ErrInvalidCanonical
			}
		}
		name = &normalized
	}
	return s.changeNames(ctx, d, func(tx *sql.Tx, site *models.Domain, aliases []models.Domain) error {
		if name != nil && *name != "" && *name != site.Name {
			allowed := false
			for _, alias := range aliases {
				if alias.Name == *name && alias.AccountID == site.AccountID {
					allowed = true
					break
				}
			}
			if !allowed {
				return ErrInvalidCanonical
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE static_sites SET canonical_name=COALESCE($2,canonical_name),spa_mode=COALESCE($3,spa_mode),updated_at=now() WHERE domain_id=$1", site.ID, name, mode)
		if err != nil {
			return fmt.Errorf("set static site settings: %w", err)
		}
		return nil
	})
}

// AddStaticSite creates a dedicated site's domain, routing and preferred
// name in a single transaction. Name admission repeats under the write lock.
func (s *Service) AddStaticSite(ctx context.Context, d *models.Domain, mode, canonical *string) error {
	spa := models.StaticSPAModeAuto
	if mode != nil {
		spa = *mode
	}
	if !validSPAMode(spa) {
		return ErrInvalidSPAMode
	}
	name, err := s.namePolicy.CheckNewDomain(ctx, d.AccountID, d.Name)
	if err != nil {
		return err
	}
	d.Name = name
	if canonical != nil && *canonical != "" {
		normalized, err := domainname.Normalize(*canonical)
		if err != nil || normalized != name {
			return ErrInvalidCanonical
		}
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
			return err
		}
		a, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, d.AccountID)
		if err != nil {
			return err
		}
		if a == nil {
			return ErrDomainGone
		}
		if a.EffectiveStatus() != models.StatusActive {
			return ErrAccountSuspended
		}
		if err := service.AddStaticSite(ctx, tx, a, d, spa); err != nil {
			return err
		}
		if canonical != nil && *canonical == "" {
			if _, err := tx.ExecContext(ctx, "UPDATE static_sites SET canonical_name='' WHERE domain_id=$1", d.ID); err != nil {
				return fmt.Errorf("unset canonical name: %w", err)
			}
		}
		return nil
	})
	if err == nil && s.events != nil {
		s.events.Emit(ctx, service.Event{Type: service.EventDomainCreated, AccountID: d.AccountID, Domain: d})
	}
	return err
}

// Lock in the same order as domain removal and publication. Re-read all
// names under the site lock so two writers cannot claim the last alias.
func (s *Service) changeNames(ctx context.Context, d *models.Domain, change func(*sql.Tx, *models.Domain, []models.Domain) error) error {
	var site *models.Domain
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := repo.LockDNSFleetActivation(ctx, tx); err != nil {
			return err
		}
		row, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrDomainGone
		}
		account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, d.AccountID)
		if err != nil {
			return fmt.Errorf("load account: %w", err)
		}
		if account == nil || account.Kind != models.KindStatic {
			return ErrNotEligible
		}
		if account.EffectiveStatus() != models.StatusActive {
			return ErrAccountSuspended
		}
		domains := repo.NewDomainRepo(tx)
		site, err = domains.FindByIDForUpdate(ctx, d.ID)
		if err != nil {
			return fmt.Errorf("load site: %w", err)
		}
		if site == nil || site.AccountID != account.ID || site.Status == models.DomainStatusDeleted {
			return ErrDomainGone
		}
		aliases, err := domains.ListParkedOn(ctx, site.ID)
		if err != nil {
			return err
		}
		return change(tx, site, aliases)
	})
	if err == nil && s.events != nil {
		s.events.Emit(ctx, service.Event{Type: service.EventDomainUpdated, AccountID: site.AccountID, Domain: site})
	}
	return err
}
