package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// CAAIssuersKey is the system_settings key holding the operator's extra
	// CAA issuer domains as a JSON array.
	CAAIssuersKey = "dns.caa.issuers"
	// caaBackfilledKey marks the one pass that gave domains created before
	// CAA records existed the panel's records.
	caaBackfilledKey = "dns.caa.backfilled"
	// CAAMaxExtraIssuers caps the operator's list.
	CAAMaxExtraIssuers = 10
	caaRecordTTL       = 3600
)

// DefaultCAAIssuers are the CAA values of the ACME providers the agent
// orders from: Let's Encrypt (production and staging) and ZeroSSL, which
// issues through Sectigo. Both are always published: the panel does not
// know a node's provider, and publishing only one would break renewals
// when the provider changes or the account moves.
var DefaultCAAIssuers = []string{"letsencrypt.org", "sectigo.com"}

var ErrInvalidCAAIssuers = errors.New("invalid CAA issuers")

// CAAService owns the panel's CAA records: one `0 issue "<ca>"` row at the
// zone apex per issuer, marked managed. Like the mail DNS rows, only managed
// rows are ever changed. A tenant CAA at the apex replaces the panel's
// rows entirely, since adding the panel's issuers would loosen the tenant's
// policy.
type CAAService struct {
	settings caaSettings
	zones    *repo.DnsZoneRepo
	records  *repo.DnsRecordRepo
	events   *EventDispatcher
	logger   *slog.Logger
	// listZones returns the zones ReconcileAll walks.
	listZones func(ctx context.Context) ([]uuid.UUID, error)
}

type caaSettings interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string) error
}

// NewCAAService builds the service. events receives a DomainDnsChanged for
// every zone ReconcileAll changes, so the zone is pushed to its node.
func NewCAAService(db *sql.DB, events *EventDispatcher) *CAAService {
	s := &CAAService{
		settings: repo.NewSystemSettingsRepo(db),
		zones:    repo.NewDnsZoneRepo(db),
		records:  repo.NewDnsRecordRepo(db),
		events:   events,
		logger:   slog.Default(),
	}
	s.listZones = func(ctx context.Context) ([]uuid.UUID, error) { return liveDomainZones(ctx, db) }
	return s
}

func liveDomainZones(ctx context.Context, db *sql.DB) ([]uuid.UUID, error) {
	rows, err := db.QueryContext(ctx, `SELECT z.id FROM dns_zones z
		JOIN domains d ON d.id = z.domain_id
		WHERE d.status <> 'deleted' ORDER BY z.id`)
	if err != nil {
		return nil, fmt.Errorf("list zones: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list zones: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// NormalizeCAAIssuers validates an operator issuer list: each value a CA
// domain name, lowercased. Duplicates and the default issuers are dropped.
func NormalizeCAAIssuers(values []string) ([]string, error) {
	out := []string{}
	for _, v := range values {
		name, err := NormalizeClientHostname(v)
		if err != nil || name == "" {
			return nil, fmt.Errorf("%w: %q is not a domain name", ErrInvalidCAAIssuers, v)
		}
		if slices.Contains(DefaultCAAIssuers, name) || slices.Contains(out, name) {
			continue
		}
		out = append(out, name)
	}
	if len(out) > CAAMaxExtraIssuers {
		return nil, fmt.Errorf("%w: at most %d values", ErrInvalidCAAIssuers, CAAMaxExtraIssuers)
	}
	return out, nil
}

// ExtraIssuers returns the operator's extra issuer domains.
func (s *CAAService) ExtraIssuers(ctx context.Context) ([]string, error) {
	raw, err := s.settings.Get(ctx, CAAIssuersKey)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", CAAIssuersKey, err)
	}
	out := []string{}
	if raw == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("decode %s: %w", CAAIssuersKey, err)
	}
	return out, nil
}

// SetExtraIssuers validates and stores the operator's list and returns it
// as stored. The caller runs ReconcileAll to publish it.
func (s *CAAService) SetExtraIssuers(ctx context.Context, values []string) ([]string, error) {
	issuers, err := NormalizeCAAIssuers(values)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(issuers)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", CAAIssuersKey, err)
	}
	if err := s.settings.Set(ctx, CAAIssuersKey, string(raw)); err != nil {
		return nil, fmt.Errorf("store %s: %w", CAAIssuersKey, err)
	}
	return issuers, nil
}

// Reconcile brings a zone's managed CAA rows in line with its domain:
// one row per issuer when the setting is on and the tenant has no apex
// CAA of its own, none otherwise. It bumps the serial when it changes
// anything and returns the domain as locked. The caller pushes the zone.
func (s *CAAService) Reconcile(ctx context.Context, zoneID uuid.UUID) (*models.Domain, bool, error) {
	var domain *models.Domain
	changed := false
	err := s.records.WithZoneLock(ctx, zoneID, func(records *repo.DnsRecordRepo) error {
		var err error
		domain, err = records.LockDomain(ctx)
		if err != nil {
			return fmt.Errorf("lock CAA domain: %w", err)
		}
		var issuers []string
		if domain.CAAEnabled {
			// Read under the zone lock: an issuer save that commits after
			// this read reconciles the zone again once the lock is free.
			extra, err := s.ExtraIssuers(ctx)
			if err != nil {
				return err
			}
			issuers = append(slices.Clone(DefaultCAAIssuers), extra...)
		}
		current, err := records.ListByZone(ctx, zoneID)
		if err != nil {
			return fmt.Errorf("list CAA records: %w", err)
		}
		create, remove := planCAARecords(domain.Name, current, issuers)
		for _, rec := range remove {
			if err := records.Delete(ctx, rec.ID); err != nil {
				return fmt.Errorf("delete CAA %s: %w", rec.Content, err)
			}
		}
		for i := range create {
			create[i].ZoneID = zoneID
			if err := records.Create(ctx, &create[i]); err != nil {
				return fmt.Errorf("create CAA %s: %w", create[i].Content, err)
			}
		}
		changed = len(create)+len(remove) > 0
		if changed {
			return records.IncrementZoneSerial(ctx)
		}
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("reconcile CAA records: %w", err)
	}
	return domain, changed, nil
}

// ReconcileDomain is Reconcile for a domain, and a no-op for a domain
// without a zone.
func (s *CAAService) ReconcileDomain(ctx context.Context, domainID uuid.UUID) (*models.Domain, bool, error) {
	zone, err := s.zones.FindByDomainID(ctx, domainID)
	if err != nil {
		return nil, false, fmt.Errorf("zone lookup: %w", err)
	}
	if zone == nil {
		return nil, false, nil
	}
	return s.Reconcile(ctx, zone.ID)
}

// ReconcileAll reconciles every live domain's zone and pushes the ones it
// changed. A zone that fails is logged and skipped; the error counts them.
func (s *CAAService) ReconcileAll(ctx context.Context) error {
	ids, err := s.listZones(ctx)
	if err != nil {
		return err
	}
	failed := 0
	for _, id := range ids {
		domain, changed, err := s.Reconcile(ctx, id)
		if err != nil {
			failed++
			s.logger.Warn("caa: zone reconcile failed", "zone_id", id, "error", err)
			continue
		}
		if changed && s.events != nil {
			s.events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: domain.AccountID, Domain: domain})
		}
	}
	if failed > 0 {
		return fmt.Errorf("reconcile CAA records: %d of %d zones failed", failed, len(ids))
	}
	return nil
}

// BackfillOnce gives domains created before the panel published CAA
// records their rows, once per installation. A failed pass leaves the
// marker unset, so the next start retries it.
func (s *CAAService) BackfillOnce(ctx context.Context) error {
	done, err := s.settings.Get(ctx, caaBackfilledKey)
	if err != nil {
		return fmt.Errorf("load %s: %w", caaBackfilledKey, err)
	}
	if done != "" {
		return nil
	}
	if err := s.ReconcileAll(ctx); err != nil {
		return err
	}
	if err := s.settings.Set(ctx, caaBackfilledKey, "done"); err != nil {
		return fmt.Errorf("store %s: %w", caaBackfilledKey, err)
	}
	s.logger.Info("caa: existing domains backfilled")
	return nil
}

// caaIssueContent is the RDATA of the panel's row for one issuer.
func caaIssueContent(issuer string) string {
	return `0 issue "` + issuer + `"`
}

// planCAARecords returns the managed apex CAA rows to create and remove so
// that the zone carries one row per issuer, or none when the tenant has an
// apex CAA of its own. Tenant rows are never returned.
func planCAARecords(domain string, current []models.DnsRecord, issuers []string) (create, remove []models.DnsRecord) {
	var managed []models.DnsRecord
	tenant := false
	for _, rec := range current {
		if dnsRecordType(rec.Type) != "CAA" || zoneOwner(rec.Name, domain) != "@" {
			continue
		}
		if rec.Managed {
			managed = append(managed, rec)
		} else {
			tenant = true
		}
	}
	want := map[string]bool{}
	if !tenant {
		for _, issuer := range issuers {
			want[caaIssueContent(issuer)] = true
		}
	}
	have := map[string]bool{}
	for _, rec := range managed {
		if want[rec.Content] && !have[rec.Content] {
			have[rec.Content] = true
			continue
		}
		remove = append(remove, rec)
	}
	for _, issuer := range issuers {
		content := caaIssueContent(issuer)
		if want[content] && !have[content] {
			have[content] = true
			create = append(create, models.DnsRecord{
				Type: "CAA", Name: "@", Content: content, TTL: caaRecordTTL, Managed: true,
			})
		}
	}
	return create, remove
}
