package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// CAAIssuersKey is the system_settings key holding the operator's extra
	// CAA issuer domains as a JSON array.
	CAAIssuersKey = "dns.caa.issuers"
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
	settings *repo.SystemSettingsRepo
	key      string
	domains  *repo.DomainRepo
	zones    *repo.DnsZoneRepo
	records  *repo.DnsRecordRepo
	events   *EventDispatcher
	logger   *slog.Logger
	// listZones returns the zones ReconcileAll walks.
	listZones func(ctx context.Context) ([]uuid.UUID, error)
}

// NewCAAService builds the service. events receives a DomainDnsChanged for
// every zone ReconcileAll changes, so the zone is pushed to its node.
func NewCAAService(db *sql.DB, events *EventDispatcher) *CAAService {
	s := &CAAService{
		key:      CAAIssuersKey,
		settings: repo.NewSystemSettingsRepo(db),
		domains:  repo.NewDomainRepo(db),
		zones:    repo.NewDnsZoneRepo(db),
		records:  repo.NewDnsRecordRepo(db),
		events:   events,
		logger:   slog.Default(),
	}
	s.listZones = func(ctx context.Context) ([]uuid.UUID, error) { return s.zones.PendingCAA(ctx, s.key, s.events != nil) }
	return s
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
		if len(out) > CAAMaxExtraIssuers {
			return nil, fmt.Errorf("%w: at most %d values", ErrInvalidCAAIssuers, CAAMaxExtraIssuers)
		}
	}
	return out, nil
}

// ExtraIssuers returns the operator's extra issuer domains.
func (s *CAAService) ExtraIssuers(ctx context.Context) ([]string, error) {
	raw, err := s.settings.Get(ctx, s.key)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", CAAIssuersKey, err)
	}
	return decodeCAAExtras(raw)
}

func decodeCAAExtras(raw string) ([]string, error) {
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
// as stored. The worker detects the changed list on its next pass.
func (s *CAAService) SetExtraIssuers(ctx context.Context, values []string) ([]string, error) {
	issuers, err := NormalizeCAAIssuers(values)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(issuers)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", CAAIssuersKey, err)
	}
	if err := s.settings.Set(ctx, s.key, string(raw)); err != nil {
		return nil, fmt.Errorf("store %s: %w", CAAIssuersKey, err)
	}
	return issuers, nil
}

// Reconcile brings a zone's managed CAA rows in line with its domain:
// one row per issuer when the setting is on and the tenant has no apex
// CAA of its own, none otherwise. It bumps the serial when it changes
// anything and returns the domain as locked. The caller pushes the zone.
func (s *CAAService) Reconcile(ctx context.Context, zoneID uuid.UUID) (*models.Domain, bool, error) {
	result, err := s.reconcileZone(ctx, zoneID, false)
	return result.domain, result.changed, err
}

// SeedZone makes the first DNS tab read reflect the policy immediately.
// The worker owns delivery even if the request ends before it wakes up.
func (s *CAAService) SeedZone(ctx context.Context, zoneID uuid.UUID) (bool, error) {
	needed, err := s.zones.NeedsCAASeed(ctx, zoneID)
	if err != nil || !needed {
		return false, err
	}
	result, err := s.reconcileZone(ctx, zoneID, true)
	if err != nil {
		return false, err
	}
	if result.pending != nil {
		RequestCAAPublication()
	}
	return result.changed, nil
}

type caaResult struct {
	domain  *models.Domain
	changed bool
	pending *uuid.UUID
	placed  bool
}

func (s *CAAService) reconcileZone(ctx context.Context, zoneID uuid.UUID, background bool) (caaResult, error) {
	var result caaResult
	err := s.records.WithZoneLock(ctx, zoneID, func(records *repo.DnsRecordRepo) error {
		var err error
		result, err = s.apply(ctx, records, zoneID, background)
		if err != nil {
			return err
		}
		if result.changed {
			return records.IncrementZoneSerial(ctx)
		}
		return nil
	})
	if err != nil {
		return caaResult{}, fmt.Errorf("reconcile CAA records: %w", err)
	}
	return result, nil
}

func (s *CAAService) apply(ctx context.Context, records *repo.DnsRecordRepo, zoneID uuid.UUID, background bool) (caaResult, error) {
	domain, err := records.LockDomain(ctx)
	if err != nil {
		return caaResult{}, fmt.Errorf("lock CAA domain: %w", err)
	}
	state, err := records.CAAState(ctx, s.key)
	if err != nil {
		return caaResult{}, fmt.Errorf("read CAA policy: %w", err)
	}
	var issuers []string
	if !domain.CAAEnabled {
		state.Omitted = []string{}
	} else if state.Version == nil || *state.Version == "" || agentSupportsCAA(*state.Version) {
		extra, err := decodeCAAExtras(state.Extra)
		if err != nil {
			return caaResult{}, err
		}
		for _, issuer := range append(slices.Clone(DefaultCAAIssuers), extra...) {
			if !slices.Contains(state.Omitted, caaIssueContent(issuer)) {
				issuers = append(issuers, issuer)
			}
		}
	}
	current, err := records.ListByZone(ctx, zoneID)
	if err != nil {
		return caaResult{}, fmt.Errorf("list CAA records: %w", err)
	}
	create, remove := planCAARecords(domain.Name, current, issuers)
	for _, rec := range remove {
		if err := records.Delete(ctx, rec.ID); err != nil {
			return caaResult{}, fmt.Errorf("delete CAA %s: %w", rec.ID, err)
		}
	}
	for i := range create {
		create[i].ZoneID = zoneID
		if err := records.Create(ctx, &create[i]); err != nil {
			return caaResult{}, fmt.Errorf("create CAA: %w", err)
		}
	}
	changed := len(create)+len(remove) > 0
	// A tenant policy deferred at the transport also needs a push after
	// upgrade, even though no managed row changed.
	refresh := state.DestinationChanged && state.Placed && state.Version != nil && agentSupportsCAA(*state.Version) &&
		slices.ContainsFunc(current, func(r models.DnsRecord) bool { return dnsRecordType(r.Type) == "CAA" })
	if refresh || (changed && (background || state.Pending != nil || state.IssuersChanged)) {
		id := uuid.New()
		state.Pending = &id
	}
	if err := records.SaveCAAState(ctx, state); err != nil {
		return caaResult{}, fmt.Errorf("save CAA publication: %w", err)
	}
	return caaResult{domain, changed, state.Pending, state.Placed}, nil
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

// Saves coalesce locally. Polling picks up changes made by another
// replica and work interrupted before the notification.
var caaWake = make(chan struct{}, 1)

func RequestCAAPublication() {
	select {
	case caaWake <- struct{}{}:
	default:
	}
}

// Run uses persisted zone state for both initial backfill and later saves.
// Only a successful synchronous delivery clears a pending publication.
func (s *CAAService) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := s.ReconcileAll(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("CAA publication failed, will retry", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-caaWake:
		}
	}
}

func (s *CAAService) ReconcileAll(ctx context.Context) error {
	ids, err := s.listZones(ctx)
	if err != nil {
		return err
	}
	failed := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.publish(ctx, id); err != nil {
			failed++
			s.logger.Warn("caa: zone reconcile failed", "zone_id", id, "error", err)
		}
	}
	if failed > 0 {
		return fmt.Errorf("reconcile CAA records: %d of %d zones failed", failed, len(ids))
	}
	return nil
}

func (s *CAAService) publish(ctx context.Context, id uuid.UUID) error {
	result, err := s.reconcileZone(ctx, id, true)
	if err != nil || result.pending == nil {
		return err
	}
	if s.events == nil {
		// HTTP-only panels maintain local records without attempting a dial.
		return nil
	}
	if result.placed {
		ctx, done := SynchronousAgentPushes(ctx)
		s.events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: result.domain.AccountID, Domain: result.domain, Replay: !result.changed})
		if err := done(); err != nil {
			return err
		}
	} else {
		// No agent owns this zone yet. Placement publishes its current state.
		s.events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: result.domain.AccountID, Domain: result.domain})
	}
	return s.zones.ConfirmCAA(ctx, id, *result.pending)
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

// Mutate commits a tenant edit and its resulting apex policy together.
// A failed reconciliation must never leave a broader policy to be pushed.
func (s *CAAService) Mutate(ctx context.Context, zoneID uuid.UUID, edit func(*repo.DnsRecordRepo) error) error {
	return s.records.WithZoneLock(ctx, zoneID, func(records *repo.DnsRecordRepo) error {
		if err := edit(records); err != nil {
			return err
		}
		if _, err := s.apply(ctx, records, zoneID, false); err != nil {
			return err
		}
		return records.IncrementZoneSerial(ctx)
	})
}

// CreateTenantRecord claims a matching managed row. The repository's
// idempotent insert would otherwise leave the panel's other issuers active.
func (s *CAAService) CreateTenantRecord(ctx context.Context, rec *models.DnsRecord) error {
	return s.Mutate(ctx, rec.ZoneID, func(records *repo.DnsRecordRepo) error {
		requested := *rec
		if err := records.Create(ctx, rec); err != nil {
			return err
		}
		if !rec.Managed {
			return nil
		}
		rec.Managed = false
		rec.TTL = requested.TTL
		rec.Comment = requested.Comment
		return records.Update(ctx, rec)
	})
}

// SetEnabled commits the switch and its records together. The two results
// distinguish an audited setting change from a serial change to publish.
func (s *CAAService) SetEnabled(ctx context.Context, domain *models.Domain, enabled bool) (settingChanged, recordsChanged bool, err error) {
	zone, err := s.zones.FindByDomainID(ctx, domain.ID)
	if err != nil {
		return false, false, fmt.Errorf("find CAA zone: %w", err)
	}
	if zone == nil {
		if domain.CAAEnabled == enabled {
			return false, false, nil
		}
		if err := s.domains.SetCAAEnabled(ctx, domain.ID, enabled); err != nil {
			return false, false, err
		}
		return true, false, nil
	}
	err = s.records.WithZoneLock(ctx, zone.ID, func(records *repo.DnsRecordRepo) error {
		current, err := records.LockDomain(ctx)
		if err != nil {
			return err
		}
		settingChanged = current.CAAEnabled != enabled
		if settingChanged {
			if err := records.SetZoneCAAEnabled(ctx, current.ID, enabled); err != nil {
				return err
			}
		}
		result, err := s.apply(ctx, records, zone.ID, false)
		if err != nil {
			return err
		}
		recordsChanged = result.changed
		if recordsChanged {
			return records.IncrementZoneSerial(ctx)
		}
		return nil
	})
	if err != nil {
		return false, false, fmt.Errorf("set CAA policy: %w", err)
	}
	return settingChanged, recordsChanged, nil
}
