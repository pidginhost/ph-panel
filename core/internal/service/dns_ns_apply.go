package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var (
	ErrNSApplyRunning         = repo.ErrNSApplyRunning
	ErrNSApplyRevisionChanged = repo.ErrNSApplyRevisionChanged
	ErrNSApplyNotRunning      = repo.ErrNSApplyNotRunning
)

const (
	// nsApplyBatch is how many zones one tick rewrites or checks.
	nsApplyBatch = 200
	// nsProbeParallel bounds concurrent DNS checks, so a dead node costs
	// a batch a few probe timeouts rather than one per zone.
	nsProbeParallel = 16
	nsApplyInterval = 5 * time.Second
	nsApplyLease    = 5 * time.Minute
	nsApplyRefresh  = time.Minute
	// NSApplyPendingListLimit caps the pending zones the status lists.
	NSApplyPendingListLimit = 200
)

// NSApplyService rewrites every zone's apex NS to one fleet nameserver
// revision and then checks that each zone's node serves it. The job is
// durable: the apply phase commits its cursor with each zone, the verify
// phase with each batch, and a runner that dies leaves a lease the next
// one takes over.
type NSApplyService struct {
	jobs     *repo.DnsNSApplyRepo
	fleet    *FleetNameserverService
	events   *EventDispatcher
	probe    func(ctx context.Context, server netip.AddrPort, zone string) (string, []string, error)
	claimant string
	logger   *slog.Logger
}

// NewNSApplyService builds the service. claimant names this runner in the
// job lease and only matters to Tick. A nil logger falls back to
// slog.Default.
func NewNSApplyService(db *sql.DB, events *EventDispatcher, claimant string, logger *slog.Logger) *NSApplyService {
	if logger == nil {
		logger = slog.Default()
	}
	return &NSApplyService{
		jobs:     repo.NewDnsNSApplyRepo(db),
		fleet:    NewFleetNameserverService(repo.NewSystemSettingsRepo(db), repo.NewNodeRepo(db), logger),
		events:   events,
		probe:    dnsprobe.QuerySOAAndNS,
		claimant: claimant,
		logger:   logger,
	}
}

// Start creates a job for the committed fleet nameservers. It returns
// ErrNSApplyRunning while another job is unfinished and
// ErrNSApplyRevisionChanged when the setting changed while it was read.
func (s *NSApplyService) Start(ctx context.Context, actor string) (*models.NSApplyJob, error) {
	fleet, err := s.fleet.Load(ctx)
	if err != nil {
		return nil, err
	}
	if s.events != nil {
		// Zones of domains created while the setting was unset are made
		// first, so the job rewrites and verifies them too.
		s.events.Emit(ctx, Event{Type: EventFleetNameserversSet})
	}
	job, err := s.jobs.Create(ctx, FleetNameserversKey, fleet.Revision, fleet.AbsoluteNames())
	if err != nil {
		return nil, err
	}
	s.logger.InfoContext(ctx, "nameserver apply job started", "job_id", job.ID, "revision", job.SettingsRevision, "actor", actor)
	return job, nil
}

// Cancel stops the unfinished job.
func (s *NSApplyService) Cancel(ctx context.Context) (*models.NSApplyJob, error) {
	return s.jobs.Cancel(ctx)
}

// Status returns the latest job, nil when there has been none, and its
// pending zones up to NSApplyPendingListLimit with their total.
func (s *NSApplyService) Status(ctx context.Context) (*models.NSApplyJob, []models.NSApplyPendingZone, int, error) {
	job, err := s.jobs.Latest(ctx)
	if err != nil || job == nil {
		return nil, nil, 0, err
	}
	pending, total, err := s.jobs.PendingZones(ctx, job.ID, NSApplyPendingListLimit)
	if err != nil {
		return nil, nil, 0, err
	}
	return job, pending, total, nil
}

// Run ticks until ctx ends.
func (s *NSApplyService) Run(ctx context.Context) {
	ticker := time.NewTicker(nsApplyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Tick(ctx); err != nil {
				s.logger.WarnContext(ctx, "nameserver apply tick failed", "error", err)
			}
		}
	}
}

// Tick claims the unfinished job, unless another runner holds it, and
// runs one batch of its current phase.
func (s *NSApplyService) Tick(ctx context.Context) (retErr error) {
	job, err := s.jobs.ClaimNext(ctx, s.claimant, nsApplyLease)
	if err != nil || job == nil {
		return err
	}
	stepCtx, cancel := context.WithCancel(ctx)
	stop := keepAlive(stepCtx, nsApplyRefresh, func(ctx context.Context) error {
		return s.jobs.RefreshLease(ctx, job.ID, s.claimant)
	}, cancel, s.logger)
	defer func() {
		cancel()
		stop()
		releaseCtx, releaseCancel := finalizeContext(ctx)
		defer releaseCancel()
		retErr = errors.Join(retErr, s.jobs.ReleaseLease(releaseCtx, job.ID, s.claimant))
	}()
	if job.Phase == models.NSApplyPhaseApply {
		return s.applyBatch(stepCtx, job)
	}
	return s.verifyBatch(stepCtx, job)
}

// applyBatch rewrites the next batch of zones, or starts verification
// once none are left. DomainDnsChanged goes out after each zone commits.
func (s *NSApplyService) applyBatch(ctx context.Context, job *models.NSApplyJob) error {
	zones, err := s.jobs.ZonesAfter(ctx, job.ID, job.Cursor, nsApplyBatch)
	if err != nil {
		return err
	}
	if len(zones) == 0 {
		return s.jobs.StartVerify(ctx, job.ID, s.claimant)
	}
	for _, zoneID := range zones {
		domain, err := s.jobs.ApplyZone(ctx, job, s.claimant, zoneID)
		switch {
		case err == nil:
			if domain != nil {
				s.emitDNSChanged(ctx, domain)
			}
		case errors.Is(err, sql.ErrNoRows):
			// Deleted since it was listed; the next zone moves the cursor past it.
		case errors.Is(err, repo.ErrJobNotRunning), ctx.Err() != nil:
			return err
		default:
			s.logger.WarnContext(ctx, "nameserver apply: zone not rewritten", "job_id", job.ID, "zone_id", zoneID, "error", err)
			if ferr := s.jobs.FailZone(ctx, job.ID, s.claimant, zoneID, err.Error()); ferr != nil {
				return errors.Join(err, ferr)
			}
		}
	}
	return nil
}

func (s *NSApplyService) emitDNSChanged(ctx context.Context, domain *models.Domain) {
	if s.events == nil {
		return
	}
	s.events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: domain.AccountID, Domain: domain})
}

// verifyBatch checks the next batch of unverified zones. Past the last
// one it starts the next pass from the first, so pending zones are
// checked again until each verifies or the operator cancels.
func (s *NSApplyService) verifyBatch(ctx context.Context, job *models.NSApplyJob) error {
	targets, err := s.jobs.VerifyTargets(ctx, job.ID, job.Cursor, nsApplyBatch)
	if err != nil {
		return err
	}
	results := make([]repo.NSVerifyResult, len(targets))
	sem := make(chan struct{}, nsProbeParallel)
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			served, retry := s.check(ctx, job.Nameservers, t)
			result := repo.NSVerifyResult{ZoneID: t.ZoneID, Served: served}
			if retry && !t.Repushed && s.events != nil {
				// Persist delivery only after the agent accepts it. A crash
				// before this batch commits safely repeats the same desired state.
				pushCtx, pushResult := SynchronousAgentPushes(ctx)
				s.emitDNSChanged(pushCtx, &t.Domain)
				if err := pushResult(); err != nil {
					s.logger.WarnContext(ctx, "nameserver recovery push failed", "zone_id", t.ZoneID, "error", err)
				} else {
					result.Repushed = true
				}
			}
			results[i] = result
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	var next *uuid.UUID
	if len(targets) == nsApplyBatch {
		next = &targets[len(targets)-1].ZoneID
	}
	return s.jobs.RecordVerify(ctx, job.ID, s.claimant, results, next)
}

// check asks each literal address of the zone's node for the zone's SOA
// and NS. It returns "" when every address serves want with want[0] as
// MNAME, and otherwise the first difference. retry reports that the zone
// has a node address and may need a lost push replayed, including when the
// server refuses a zone it has never received.
func (s *NSApplyService) check(ctx context.Context, want []string, t repo.NSVerifyTarget) (served string, retry bool) {
	if !t.HasNode {
		return "account has no node", false
	}
	// Node addresses are operator-entered, so private ranges are fine,
	// but only a literal is dialed: a legacy hostname is never resolved.
	var addrs []netip.Addr
	for _, raw := range []string{t.NodeIPv4, t.NodeIPv6} {
		if a, err := netip.ParseAddr(raw); err == nil && a.Zone() == "" {
			addrs = append(addrs, a.Unmap())
		}
	}
	if len(addrs) == 0 {
		return "node has no literal address", false
	}
	wantNS := make([]string, len(want))
	for i, n := range want {
		wantNS[i] = strings.ToLower(n)
	}
	slices.Sort(wantNS)
	for _, a := range addrs {
		mname, ns, err := s.probe(ctx, netip.AddrPortFrom(a, 53), t.Domain.Name)
		if err != nil {
			return err.Error(), true
		}
		if mname != strings.ToLower(want[0]) || !slices.Equal(ns, wantNS) {
			return fmt.Sprintf("%s served MNAME %s NS %s", a, mname, strings.Join(ns, " ")), true
		}
	}
	return "", false
}
