package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// delegationMaxAge is how long a check, including an unknown one,
	// answers for the settings revision it compared with.
	delegationMaxAge = 5 * time.Minute
	// delegationManualWindow bounds "Check now": once per domain and
	// delegationManualPerAccount per account within the window.
	delegationManualWindow     = time.Minute
	delegationManualPerAccount = 10
	delegationWorkers          = 4
	// delegationQueueLimit bounds the background queue; a domain left out
	// is queued again by the next view that finds it stale.
	delegationQueueLimit = 1000
)

// ErrDelegationDomainNotFound reports a domain that does not exist or
// belongs to another account; callers answer both the same way.
var ErrDelegationDomainNotFound = errors.New("domain not found")

// ErrRateLimited refuses a manual check. RetryAfter is a whole number of
// seconds.
type ErrRateLimited struct {
	RetryAfter time.Duration
}

func (e ErrRateLimited) Error() string {
	return fmt.Sprintf("delegation check rate limited, retry in %s", e.RetryAfter)
}

// DelegationView is what an account sees about one domain's delegation.
// Stale means the check is missing, older than five minutes or made for an
// earlier nameserver setting, and a refresh is queued.
type DelegationView struct {
	DomainID   uuid.UUID  `json:"domain_id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	ObservedNS []string   `json:"observed_ns"`
	SoleParent bool       `json:"sole_parent"`
	CheckedAt  *time.Time `json:"checked_at"`
	Stale      bool       `json:"stale"`
	Error      string     `json:"error"`
}

type delegationChecker interface {
	Check(ctx context.Context, domain string, expected []string) dnsprobe.DelegationResult
}

type txtLookup interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

type operatorNames interface {
	OperatorReserved(ctx context.Context, name string) (bool, error)
}

const (
	// ownershipSweepInterval paces the sweep of unverified domains; those
	// older than 30 days are swept every ownershipSweepOldEvery passes.
	ownershipSweepInterval = 10 * time.Minute
	ownershipSweepOldEvery = 6
)

// OwnershipView is what an account sees about one domain's ownership
// verification: whether it is verified, how, and the TXT record that
// verifies it.
type OwnershipView struct {
	DomainID   uuid.UUID  `json:"domain_id"`
	Name       string     `json:"name"`
	Verified   bool       `json:"verified"`
	Via        string     `json:"via"`
	VerifiedAt *time.Time `json:"verified_at"`
	TXTName    string     `json:"txt_name"`
	TXTValue   string     `json:"txt_value"`
}

func toOwnershipView(d *models.Domain) OwnershipView {
	return OwnershipView{
		DomainID: d.ID, Name: d.Name, Verified: d.OwnershipVerifiedAt != nil, Via: d.OwnershipVerifiedVia,
		VerifiedAt: d.OwnershipVerifiedAt, TXTName: models.OwnershipTXTLabel + "." + d.Name,
		TXTValue: models.OwnershipTXTPrefix + d.OwnershipToken,
	}
}

// DelegationService serves cached delegation checks of an account's
// domains and refreshes stale ones on a bounded worker pool. Every method
// authorizes the domain against the account before reading its check.
type DelegationService struct {
	checks  *repo.DelegationRepo
	domains *repo.DomainRepo
	fleet   *FleetNameserverService
	checker delegationChecker
	logger  *slog.Logger

	// Ownership verification; unset until WithOwnership.
	reserved operatorNames
	txt      txtLookup
	events   *EventDispatcher

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	queue   []uuid.UUID
	queued  map[uuid.UUID]bool // queued or being checked
	workers int
	space   chan struct{} // closed when a full queue has room again
}

// NewDelegationService builds the service. Workers start on demand and
// stop when the queue drains; Close stops them for good. A nil logger
// falls back to slog.Default.
func NewDelegationService(db *sql.DB, checker delegationChecker, logger *slog.Logger) *DelegationService {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &DelegationService{
		checks:  repo.NewDelegationRepo(db),
		domains: repo.NewDomainRepo(db),
		fleet:   NewFleetNameserverService(repo.NewSystemSettingsRepo(db), repo.NewNodeRepo(db), logger),
		checker: checker,
		logger:  logger,
		ctx:     ctx,
		cancel:  cancel,
		queued:  map[uuid.UUID]bool{},
	}
}

// WithOwnership turns on ownership verification: a check that finds the
// domain delegated to the fleet nameservers, fully or in part, or finds its
// TXT record holding the domain's token, marks the domain verified and
// emits EventDomainOwnershipVerified. Names reserved for the operator are
// never verified here.
func (s *DelegationService) WithOwnership(reserved operatorNames, txt txtLookup, events *EventDispatcher) *DelegationService {
	s.reserved, s.txt, s.events = reserved, txt, events
	return s
}

// Close cancels queued and running background checks and waits for the
// workers to exit.
func (s *DelegationService) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

// Get returns domainID's last check, queuing a refresh when it is stale.
func (s *DelegationService) Get(ctx context.Context, accountID, domainID uuid.UUID) (DelegationView, error) {
	row, _, err := s.owned(ctx, accountID, domainID)
	if err != nil {
		return DelegationView{}, err
	}
	return s.viewAndQueue(row), nil
}

// ListForAccount returns every live domain of accountID with its last
// check and queues refreshes of the stale ones.
func (s *DelegationService) ListForAccount(ctx context.Context, accountID uuid.UUID) ([]DelegationView, error) {
	fleet, err := s.fleet.Load(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.checks.ListForAccount(ctx, accountID, uuid.NullUUID{}, fleet.Revision, delegationMaxAge)
	if err != nil {
		return nil, err
	}
	views := make([]DelegationView, len(rows))
	for i, row := range rows {
		views[i] = s.viewAndQueue(row)
	}
	return views, nil
}

// CheckNow checks domainID immediately, at most once a minute per domain
// and delegationManualPerAccount times a minute per account. A refused
// request returns ErrRateLimited with the cached view.
func (s *DelegationService) CheckNow(ctx context.Context, accountID, domainID uuid.UUID) (DelegationView, error) {
	row, fleet, err := s.owned(ctx, accountID, domainID)
	if err != nil {
		return DelegationView{}, err
	}
	wait, err := s.checks.ReserveManual(ctx, accountID, domainID, fleet.Revision, delegationManualWindow, delegationManualPerAccount)
	if err != nil {
		return DelegationView{}, err
	}
	if wait > 0 {
		return s.viewAndQueue(row), ErrRateLimited{RetryAfter: wait}
	}
	checked, err := s.check(ctx, domainID, row.DomainName, fleet)
	if err != nil {
		if checked.CheckedAt == nil {
			return DelegationView{}, err
		}
		// The delegation result remains usable when the separate TXT check fails.
		s.logger.Warn("ownership verification failed", "domain_id", domainID, "error", err)
	}
	return toDelegationView(checked), nil
}

// owned loads domainID's row if accountID owns it, along with the current
// fleet setting. Ownership is checked first so a foreign domain never
// reveals anything else.
func (s *DelegationService) owned(ctx context.Context, accountID, domainID uuid.UUID) (repo.DelegationCheck, FleetNameservers, error) {
	fleet, fleetErr := s.fleet.Load(ctx)
	rows, err := s.checks.ListForAccount(ctx, accountID, uuid.NullUUID{UUID: domainID, Valid: true}, fleet.Revision, delegationMaxAge)
	switch {
	case err != nil:
		return repo.DelegationCheck{}, FleetNameservers{}, err
	case len(rows) == 0:
		return repo.DelegationCheck{}, FleetNameservers{}, ErrDelegationDomainNotFound
	case fleetErr != nil:
		return repo.DelegationCheck{}, FleetNameservers{}, fleetErr
	}
	return rows[0], fleet, nil
}

// check runs one check and stores it. A caller that goes away stores
// nothing; the check's own deadline stores an unknown outcome.
func (s *DelegationService) check(ctx context.Context, domainID uuid.UUID, name string, fleet FleetNameservers) (repo.DelegationCheck, error) {
	res := s.checker.Check(ctx, name, fleet.AbsoluteNames())
	if err := ctx.Err(); err != nil {
		return repo.DelegationCheck{}, err
	}
	row := repo.DelegationCheck{
		DomainID: domainID, DomainName: name, SettingsRevision: fleet.Revision,
		Status: res.Status, ObservedNS: res.ObservedNS, SoleParent: res.SoleParent, Error: res.Error, Fresh: true,
	}
	if err := s.checks.Store(ctx, &row); err != nil {
		return repo.DelegationCheck{}, err
	}
	return row, s.verifyOwnership(ctx, domainID, row)
}

// verifyOwnership marks domainID verified when delegation, a delegation
// status just observed, proves it, or else its TXT record does. It does
// nothing without WithOwnership, for a verified or removed domain, and for
// a name reserved for the operator.
func (s *DelegationService) verifyOwnership(ctx context.Context, domainID uuid.UUID, delegation repo.DelegationCheck) error {
	if s.reserved == nil {
		return nil
	}
	d, err := s.domains.FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("load domain %s: %w", domainID, err)
	}
	if d == nil || d.Status == models.DomainStatusDeleted || d.OwnershipVerifiedAt != nil {
		return nil
	}
	reserved, err := s.reserved.OperatorReserved(ctx, d.Name)
	if err != nil || reserved {
		return err
	}
	via := ""
	if delegation.Status == dnsprobe.DelegationPointed || delegation.Status == dnsprobe.DelegationPartial {
		// A check may outlive the settings it compared against.
		fleet, err := s.fleet.Load(ctx)
		if err != nil && !errors.Is(err, ErrFleetNameserversUnset) {
			return err
		}
		if err == nil && fleet.Revision == delegation.SettingsRevision {
			via = models.OwnershipViaDelegation
		}
	}
	if via == "" {
		view := toOwnershipView(d)
		values, err := s.txt.LookupTXT(ctx, view.TXTName)
		if err != nil {
			return fmt.Errorf("look up %s: %w", view.TXTName, err)
		}
		for _, v := range values {
			if strings.TrimSpace(v) == view.TXTValue {
				via = models.OwnershipViaTXT
				break
			}
		}
	}
	if via == "" {
		return nil
	}
	if via == models.OwnershipViaTXT {
		// A node, brand or fleet name may have changed during the DNS query.
		reserved, err = s.reserved.OperatorReserved(ctx, d.Name)
		if err != nil || reserved {
			return err
		}
	}
	marked, err := s.domains.MarkOwnershipVerified(ctx, d.ID, via)
	if err != nil || !marked {
		return err
	}
	s.logger.Info("domain ownership verified", "domain_id", d.ID, "domain", d.Name, "via", via)
	if s.events != nil {
		s.events.Emit(ctx, Event{Type: EventDomainOwnershipVerified, AccountID: d.AccountID, Domain: &models.Domain{ID: d.ID}})
	}
	return nil
}

// ownedDomain loads domainID if accountID owns it and it is live.
func (s *DelegationService) ownedDomain(ctx context.Context, accountID, domainID uuid.UUID) (*models.Domain, error) {
	d, err := s.domains.FindByID(ctx, domainID)
	if err != nil {
		return nil, fmt.Errorf("load domain %s: %w", domainID, err)
	}
	if d == nil || d.AccountID != accountID || d.Status == models.DomainStatusDeleted {
		return nil, ErrDelegationDomainNotFound
	}
	return d, nil
}

// Ownership returns domainID's ownership state and the TXT record that
// verifies it.
func (s *DelegationService) Ownership(ctx context.Context, accountID, domainID uuid.UUID) (OwnershipView, error) {
	d, err := s.ownedDomain(ctx, accountID, domainID)
	if err != nil {
		return OwnershipView{}, err
	}
	return toOwnershipView(d), nil
}

// VerifyNow checks an unverified domain's delegation and TXT record now,
// within CheckNow's limits; without fleet nameservers only the TXT record.
// A refused request returns ErrRateLimited with the current view.
func (s *DelegationService) VerifyNow(ctx context.Context, accountID, domainID uuid.UUID) (OwnershipView, error) {
	d, err := s.ownedDomain(ctx, accountID, domainID)
	if err != nil {
		return OwnershipView{}, err
	}
	if d.OwnershipVerifiedAt != nil {
		return toOwnershipView(d), nil
	}
	fleet, err := s.fleet.Load(ctx)
	unset := errors.Is(err, ErrFleetNameserversUnset)
	if err != nil && !unset {
		return OwnershipView{}, err
	}
	wait, err := s.checks.ReserveManual(ctx, accountID, domainID, fleet.Revision, delegationManualWindow, delegationManualPerAccount)
	if err != nil {
		return OwnershipView{}, err
	}
	if wait > 0 {
		return toOwnershipView(d), ErrRateLimited{RetryAfter: wait}
	}
	if unset {
		err = s.verifyOwnership(ctx, domainID, repo.DelegationCheck{})
	} else {
		_, err = s.check(ctx, domainID, d.Name, fleet)
	}
	if err != nil {
		return OwnershipView{}, err
	}
	return s.Ownership(ctx, accountID, domainID)
}

// SweepOwnership queues a check of every unverified domain added in the
// last 30 days, or of all of them with includeOld, on the worker pool.
// includeOld also withdraws legacy verifications of operator names.
func (s *DelegationService) SweepOwnership(ctx context.Context, includeOld bool) error {
	if s.reserved == nil {
		return nil
	}
	if !includeOld {
		return s.queueUnverified(ctx, false)
	}
	// Neither a slow legacy lookup nor a full DNS queue should hold up
	// the other pass. Report both failures without cancelling either.
	withdrawal := make(chan error, 1)
	go func() { withdrawal <- s.withdrawReservedLegacy(ctx) }()
	queueErr := s.queueUnverified(ctx, true)
	return errors.Join(queueErr, <-withdrawal)
}

func (s *DelegationService) queueUnverified(ctx context.Context, includeOld bool) error {
	var after uuid.UUID
	for {
		ids, err := s.domains.ListOwnershipUnverified(ctx, includeOld, after, delegationQueueLimit)
		if err != nil {
			return err
		}
		for _, id := range ids {
			// Interactive views may drop a refresh. A sweep must wait for
			// capacity without holding a database connection or the mutex.
			for space := s.enqueue(id); space != nil; space = s.enqueue(id) {
				select {
				case <-space:
				case <-ctx.Done():
					return ctx.Err()
				case <-s.ctx.Done():
					return s.ctx.Err()
				}
			}
		}
		if len(ids) < delegationQueueLimit {
			return nil
		}
		after = ids[len(ids)-1]
	}
}

// withdrawReservedLegacy clears the upgrade's verification of every domain
// that equals or is a parent of an operator hostname: no tenant proved it
// owns one, and its mail would claim the operator's names. An owner can
// verify such a domain again.
func (s *DelegationService) withdrawReservedLegacy(ctx context.Context) error {
	var after uuid.UUID
	var firstErr error
	for {
		page, err := s.domains.ListOwnershipLegacy(ctx, after, delegationQueueLimit)
		if err != nil {
			return errors.Join(firstErr, err)
		}
		for _, d := range page {
			if err := ctx.Err(); err != nil {
				return errors.Join(firstErr, err)
			}
			reserved, err := s.reserved.OperatorReserved(ctx, d.Name)
			var withdrawn bool
			if err == nil && reserved {
				withdrawn, err = s.domains.WithdrawLegacyOwnership(ctx, d.ID)
			}
			// A bad row must not hide later operator names. Bound the
			// error report even when the policy lookup fails for every row.
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("review legacy ownership of %s: %w", d.ID, err)
			}
			if !withdrawn {
				continue
			}
			s.logger.Warn("legacy domain ownership withdrawn: operator hostname", "domain_id", d.ID, "domain", d.Name)
			if s.events != nil {
				s.events.Emit(ctx, Event{Type: EventDomainUpdated, AccountID: d.AccountID,
					Domain: &models.Domain{ID: d.ID, AccountID: d.AccountID}})
			}
		}
		if len(page) < delegationQueueLimit {
			return firstErr
		}
		after = page[len(page)-1].ID
	}
}

// StartOwnershipSweep runs SweepOwnership every ten minutes, including
// older domains once an hour, until Close.
func (s *DelegationService) StartOwnershipSweep() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(ownershipSweepInterval)
		defer ticker.Stop()
		for pass := 0; ; pass++ {
			if err := s.SweepOwnership(s.ctx, pass%ownershipSweepOldEvery == 0); err != nil && s.ctx.Err() == nil {
				s.logger.Warn("ownership sweep failed", "error", err)
			}
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *DelegationService) viewAndQueue(row repo.DelegationCheck) DelegationView {
	if !row.Fresh {
		s.enqueue(row.DomainID)
	}
	return toDelegationView(row)
}

func toDelegationView(row repo.DelegationCheck) DelegationView {
	v := DelegationView{
		DomainID: row.DomainID, Name: row.DomainName, Status: row.Status, ObservedNS: row.ObservedNS,
		SoleParent: row.SoleParent, CheckedAt: row.CheckedAt, Stale: !row.Fresh, Error: row.Error,
	}
	if v.Status == "" {
		v.Status = dnsprobe.DelegationUnknown
	}
	if v.ObservedNS == nil {
		v.ObservedNS = []string{}
	}
	return v
}

// enqueue queues a background check of domainID unless one is queued or
// running, and starts a worker if fewer than delegationWorkers run.
// Only a full queue returns a channel, to signal when to retry.
func (s *DelegationService) enqueue(domainID uuid.UUID) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || s.queued[domainID] {
		return nil
	}
	if len(s.queued) >= delegationQueueLimit {
		if s.space == nil {
			s.space = make(chan struct{})
		}
		return s.space
	}
	s.queued[domainID] = true
	s.queue = append(s.queue, domainID)
	if s.workers < delegationWorkers {
		s.workers++
		s.wg.Add(1)
		go s.work()
	}
	return nil
}

func (s *DelegationService) work() {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		if len(s.queue) == 0 || s.ctx.Err() != nil {
			s.workers--
			s.mu.Unlock()
			return
		}
		domainID := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()

		if err := s.refresh(domainID); err != nil && s.ctx.Err() == nil {
			s.logger.Warn("delegation check failed", "domain_id", domainID, "error", err)
		}
		s.mu.Lock()
		delete(s.queued, domainID)
		if s.space != nil {
			close(s.space)
			s.space = nil
		}
		s.mu.Unlock()
	}
}

func (s *DelegationService) refresh(domainID uuid.UUID) error {
	d, err := s.domains.FindByID(s.ctx, domainID)
	if err != nil {
		return fmt.Errorf("load domain %s: %w", domainID, err)
	}
	if d == nil || d.Status == models.DomainStatusDeleted {
		return nil
	}
	fleet, err := s.fleet.Load(s.ctx)
	if errors.Is(err, ErrFleetNameserversUnset) {
		// No delegation to compare; a TXT record can still verify.
		return s.verifyOwnership(s.ctx, domainID, repo.DelegationCheck{})
	}
	if err != nil {
		return err
	}
	// The stale view may predate a completed refresh or a manual check.
	// Reuse the cache policy at execution time rather than probing again.
	rows, err := s.checks.ListForAccount(s.ctx, d.AccountID, uuid.NullUUID{UUID: domainID, Valid: true}, fleet.Revision, delegationMaxAge)
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[0].Fresh {
		return nil
	}
	_, err = s.check(s.ctx, domainID, d.Name, fleet)
	return err
}
