package service

import (
	"bytes"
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

// FleetNameserversKey is the system_settings key holding the published
// nameserver list. Only FleetNameserverService writes it.
const FleetNameserversKey = "dns.nameservers"

const (
	fleetNameserversVersion    = 1
	fleetNameserversMaxEntries = 4

	// fleetNameserversSeededKey records the outcome of the one seeding
	// attempt; its presence stops any later attempt.
	fleetNameserversSeededKey = "dns.nameservers.seeded"
	seedSeeded                = "seeded"
	seedSkippedNone           = "skipped_none"
	seedSkippedTooMany        = "skipped_too_many"
	seedSkippedInvalid        = "skipped_invalid"
	seedExisting              = "existing"
)

var (
	ErrFleetNameserversUnset    = errors.New("fleet nameservers are not configured")
	ErrInvalidFleetNameservers  = errors.New("invalid fleet nameservers")
	ErrFleetNameserversConflict = errors.New("fleet nameservers changed since they were read")
)

// FleetNameserver is one published nameserver name and the node that
// answers for it.
type FleetNameserver struct {
	Name   string    `json:"name"`
	NodeID uuid.UUID `json:"node_id"`
}

// FleetNameservers is one committed revision of the fleet list.
type FleetNameservers struct {
	Revision int64
	Entries  []FleetNameserver
}

type fleetNameserversDoc struct {
	Version  int               `json:"version"`
	Revision int64             `json:"revision"`
	Entries  []FleetNameserver `json:"entries"`
}

// membership is the list as DNS cluster membership: every bound node is
// an active publisher.
func (f FleetNameservers) membership() ClusterMembership {
	m := ClusterMembership{Revision: f.Revision}
	for _, e := range f.Entries {
		m.Active = append(m.Active, e.NodeID)
	}
	return m
}

// AbsoluteNames returns the names in zone-file form, each with a trailing dot.
func (f FleetNameservers) AbsoluteNames() []string {
	out := make([]string, len(f.Entries))
	for i, e := range f.Entries {
		out[i] = e.Name + "."
	}
	return out
}

// NormalizeNameserverName lowercases s and drops one trailing dot. The
// result must be a multi-label ASCII hostname: no IP literal, wildcard,
// empty label, label over 63 or name over 253 characters.
func NormalizeNameserverName(s string) (string, error) {
	name, err := NormalizeClientHostname(s)
	if err != nil || name == "" {
		return "", fmt.Errorf("%w: %q is not a valid nameserver hostname", ErrInvalidFleetNameservers, s)
	}
	return name, nil
}

type fleetNameserverSettings interface {
	Get(ctx context.Context, key string) (string, error)
	CreateAll(ctx context.Context, pairs map[string]string) (bool, error)
	UpdateIfJSONRevision(ctx context.Context, key string, revision int64, value string) (bool, error)
}

type fleetNameserverNodes interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.Node, error)
	ListDNSEnabled(ctx context.Context) ([]models.Node, error)
}

// FleetNameserverService owns the operator-set list of published
// nameservers stored under FleetNameserversKey.
type FleetNameserverService struct {
	settings fleetNameserverSettings
	nodes    fleetNameserverNodes
	logger   *slog.Logger
	events   *EventDispatcher
	db       *sql.DB
	capacity *ClusterSnapshotBuilder
	// staging routes publisher-adding edits through a stage job; see
	// WithStaging.
	staging bool
	// addresses checks renamed names against their nodes in a cluster.
	addresses nsAddressGate
}

// NewFleetNameserverService builds the service. nil logger falls back to
// slog.Default.
func NewFleetNameserverService(settings *repo.SystemSettingsRepo, nodes *repo.NodeRepo, logger *slog.Logger) *FleetNameserverService {
	if logger == nil {
		logger = slog.Default()
	}
	return &FleetNameserverService{settings: settings, nodes: nodes, logger: logger}
}

// WithStaging routes saves that add publishers through a stage job that
// activates them only once they hold every zone, and refuses removals.
func (s *FleetNameserverService) WithStaging() *FleetNameserverService {
	s.staging = true
	return s
}

// WithEvents makes every successful save emit EventFleetNameserversSet on
// events, which backfills the zones of domains created while unset.
func (s *FleetNameserverService) WithEvents(events *EventDispatcher) *FleetNameserverService {
	s.events = events
	return s
}

// WithCapacityCheck makes saves check DNS cluster snapshot capacity and
// write in one transaction on db under the DNS fleet activation lock.
func (s *FleetNameserverService) WithCapacityCheck(db *sql.DB) *FleetNameserverService {
	s.db, s.capacity = db, NewClusterSnapshotBuilder(nil)
	return s
}

// Load returns the committed list, or ErrFleetNameserversUnset when the
// operator has not configured one.
func (s *FleetNameserverService) Load(ctx context.Context) (FleetNameservers, error) {
	raw, err := s.settings.Get(ctx, FleetNameserversKey)
	if err != nil {
		return FleetNameservers{}, fmt.Errorf("load %s: %w", FleetNameserversKey, err)
	}
	return decodeFleetNameservers(raw)
}

// loadFleetNameserversTx is Load through the caller's transaction.
func loadFleetNameserversTx(ctx context.Context, q repo.DBTX) (FleetNameservers, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, FleetNameserversKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return FleetNameservers{}, fmt.Errorf("load %s: %w", FleetNameserversKey, err)
	}
	return decodeFleetNameservers(raw)
}

func decodeFleetNameservers(raw string) (FleetNameservers, error) {
	if raw == "" {
		return FleetNameservers{}, ErrFleetNameserversUnset
	}
	var doc fleetNameserversDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return FleetNameservers{}, fmt.Errorf("decode %s: %w", FleetNameserversKey, err)
	}
	if doc.Version != fleetNameserversVersion {
		return FleetNameservers{}, fmt.Errorf("decode %s: unsupported version %d", FleetNameserversKey, doc.Version)
	}
	return FleetNameservers{Revision: doc.Revision, Entries: doc.Entries}, nil
}

// Save stores entries as the next revision of whatever is stored now; see
// SaveAtRevision.
func (s *FleetNameserverService) Save(ctx context.Context, entries []FleetNameserver) (FleetNameservers, *StageJob, error) {
	cur, err := s.Load(ctx)
	if err != nil && !errors.Is(err, ErrFleetNameserversUnset) {
		return FleetNameservers{}, nil, err
	}
	return s.SaveAtRevision(ctx, cur.Revision, entries)
}

// SaveAtRevision validates entries and stores them as revision expected+1
// only while the stored revision is still expected (0 means not
// configured yet); otherwise it returns ErrFleetNameserversConflict and
// writes nothing. With staging enabled, an edit that adds publishers
// writes nothing to the setting: it returns the still-active list and the
// stage job that activates the edit once the new nodes hold every zone.
func (s *FleetNameserverService) SaveAtRevision(ctx context.Context, expected int64, entries []FleetNameserver) (FleetNameservers, *StageJob, error) {
	if s.db == nil {
		saved, err := s.storeWithoutDB(ctx, expected, entries)
		return saved, nil, err
	}
	if s.staging {
		return s.saveStaged(ctx, expected, entries)
	}
	var saved FleetNameservers
	err := repo.WithDNSFleetActivationLock(ctx, s.db, func(tx *sql.Tx) error {
		var err error
		saved, err = s.saveIfRevisionTx(ctx, tx, expected, entries)
		return err
	})
	if err != nil {
		return FleetNameservers{}, nil, err
	}
	s.emitSaved(ctx)
	return saved, nil, nil
}

// saveIfRevisionTx validates entries and writes them as revision
// expected+1 in tx, which holds the DNS fleet activation lock. Callers run
// it only after their own guards; events are theirs to emit after commit.
// The new list plus any staged candidates must fit every snapshot.
func (s *FleetNameserverService) saveIfRevisionTx(ctx context.Context, tx *sql.Tx, expected int64, entries []FleetNameserver) (FleetNameservers, error) {
	next, raw, err := s.encode(ctx, expected+1, entries)
	if err != nil {
		return FleetNameservers{}, err
	}
	if s.capacity != nil {
		membership, err := withCandidates(ctx, tx, next.membership())
		if err != nil {
			return FleetNameservers{}, err
		}
		if err := s.capacity.CheckCapacity(ctx, tx, membership, "", uuid.Nil); err != nil {
			return FleetNameservers{}, err
		}
	}
	wrote, err := repo.StoreJSONRevision(ctx, tx, FleetNameserversKey, expected, raw)
	if err != nil {
		return FleetNameservers{}, fmt.Errorf("store %s: %w", FleetNameserversKey, err)
	}
	if !wrote {
		return FleetNameservers{}, ErrFleetNameserversConflict
	}
	return next, nil
}

// storeWithoutDB is the write path of a service built without a database
// handle (no capacity check, no stages): tests and seeding helpers.
func (s *FleetNameserverService) storeWithoutDB(ctx context.Context, expected int64, entries []FleetNameserver) (FleetNameservers, error) {
	next, raw, err := s.encode(ctx, expected+1, entries)
	if err != nil {
		return FleetNameservers{}, err
	}
	var wrote bool
	if expected == 0 {
		wrote, err = s.settings.CreateAll(ctx, map[string]string{FleetNameserversKey: raw})
	} else {
		wrote, err = s.settings.UpdateIfJSONRevision(ctx, FleetNameserversKey, expected, raw)
	}
	if err != nil {
		return FleetNameservers{}, fmt.Errorf("store %s: %w", FleetNameserversKey, err)
	}
	if !wrote {
		return FleetNameservers{}, ErrFleetNameserversConflict
	}
	s.emitSaved(ctx)
	return next, nil
}

// emitSaved announces a committed setting write.
func (s *FleetNameserverService) emitSaved(ctx context.Context) {
	if s.events != nil {
		s.events.Emit(ctx, Event{Type: EventFleetNameserversSet})
	}
}

// encode validates entries and renders them as the stored document.
func (s *FleetNameserverService) encode(ctx context.Context, revision int64, entries []FleetNameserver) (FleetNameservers, string, error) {
	normalized, err := s.validate(ctx, entries)
	if err != nil {
		return FleetNameservers{}, "", err
	}
	raw, err := json.Marshal(fleetNameserversDoc{Version: fleetNameserversVersion, Revision: revision, Entries: normalized})
	if err != nil {
		return FleetNameservers{}, "", fmt.Errorf("encode %s: %w", FleetNameserversKey, err)
	}
	return FleetNameservers{Revision: revision, Entries: normalized}, string(raw), nil
}

// EnsureSeeded makes the one seeding attempt an installation gets: when
// no setting exists it writes a first list from the DNS-enabled nodes'
// hostnames, ordered by node ID, but only if every such node yields a
// valid one-to-four entry list. The outcome is recorded under
// fleetNameserversSeededKey in the same transaction, and once that
// marker exists EnsureSeeded does nothing, so a node set that becomes
// valid later is never picked up without the operator.
func (s *FleetNameserverService) EnsureSeeded(ctx context.Context) error {
	// A lost race re-reads the marker (or the setting an operator just
	// saved) on the next pass, so two passes always settle.
	for range 2 {
		done, err := s.trySeed(ctx)
		if done || err != nil {
			return err
		}
	}
	return fmt.Errorf("seed fleet nameservers: lost the write race twice")
}

func (s *FleetNameserverService) trySeed(ctx context.Context) (bool, error) {
	marker, err := s.settings.Get(ctx, fleetNameserversSeededKey)
	if err != nil {
		return false, fmt.Errorf("load %s: %w", fleetNameserversSeededKey, err)
	}
	if marker != "" {
		return true, nil
	}
	current, err := s.settings.Get(ctx, FleetNameserversKey)
	if err != nil {
		return false, fmt.Errorf("load %s: %w", FleetNameserversKey, err)
	}
	writes := map[string]string{}
	outcome := seedExisting
	if current == "" {
		writes, outcome, err = s.seedWrites(ctx)
		if err != nil {
			return false, err
		}
	}
	writes[fleetNameserversSeededKey] = outcome
	wrote, err := s.settings.CreateAll(ctx, writes)
	if err != nil {
		return false, fmt.Errorf("store %s: %w", fleetNameserversSeededKey, err)
	}
	if !wrote {
		return false, nil
	}
	switch outcome {
	case seedSeeded:
		s.logger.Info("fleet nameservers seeded from DNS-enabled nodes")
	case seedExisting:
	default:
		s.logger.Warn("fleet nameservers not seeded; configure them in the admin DNS settings", "outcome", outcome)
	}
	return true, nil
}

// seedWrites returns the keys a seed attempt stores and its outcome.
func (s *FleetNameserverService) seedWrites(ctx context.Context) (map[string]string, string, error) {
	nodes, err := s.nodes.ListDNSEnabled(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("list DNS-enabled nodes: %w", err)
	}
	switch {
	case len(nodes) == 0:
		return map[string]string{}, seedSkippedNone, nil
	case len(nodes) > fleetNameserversMaxEntries:
		return map[string]string{}, seedSkippedTooMany, nil
	}
	slices.SortFunc(nodes, func(a, b models.Node) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	entries := make([]FleetNameserver, len(nodes))
	for i, n := range nodes {
		entries[i] = FleetNameserver{Name: n.Hostname, NodeID: n.ID}
	}
	_, raw, err := s.encode(ctx, 1, entries)
	if errors.Is(err, ErrInvalidFleetNameservers) {
		s.logger.Warn("fleet nameserver seed rejected", "error", err)
		return map[string]string{}, seedSkippedInvalid, nil
	}
	if err != nil {
		return nil, "", err
	}
	return map[string]string{FleetNameserversKey: raw}, seedSeeded, nil
}

// validate normalizes names and checks the list shape and that every
// node is bound once and is active and DNS-enabled.
func (s *FleetNameserverService) validate(ctx context.Context, entries []FleetNameserver) ([]FleetNameserver, error) {
	if len(entries) == 0 || len(entries) > fleetNameserversMaxEntries {
		return nil, fmt.Errorf("%w: need 1 to %d entries, got %d", ErrInvalidFleetNameservers, fleetNameserversMaxEntries, len(entries))
	}
	out := make([]FleetNameserver, len(entries))
	names := map[string]bool{}
	nodeIDs := map[uuid.UUID]bool{}
	for i, e := range entries {
		name, err := NormalizeNameserverName(e.Name)
		if err != nil {
			return nil, err
		}
		if names[name] {
			return nil, fmt.Errorf("%w: duplicate name %s", ErrInvalidFleetNameservers, name)
		}
		if nodeIDs[e.NodeID] {
			return nil, fmt.Errorf("%w: node %s is bound more than once", ErrInvalidFleetNameservers, e.NodeID)
		}
		names[name], nodeIDs[e.NodeID] = true, true
		node, err := s.nodes.FindByID(ctx, e.NodeID)
		if err != nil {
			return nil, fmt.Errorf("load node %s: %w", e.NodeID, err)
		}
		switch {
		case node == nil:
			return nil, fmt.Errorf("%w: node %s not found", ErrInvalidFleetNameservers, e.NodeID)
		case node.Status != models.NodeStatusActive:
			return nil, fmt.Errorf("%w: node %s is not active", ErrInvalidFleetNameservers, node.Name)
		case !node.DNSEnabled:
			return nil, fmt.Errorf("%w: node %s is not DNS-enabled", ErrInvalidFleetNameservers, node.Name)
		}
		out[i] = FleetNameserver{Name: name, NodeID: e.NodeID}
	}
	return out, nil
}
