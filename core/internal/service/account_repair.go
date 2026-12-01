package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// accountRepairDelays is the wait before each repair attempt. The agent
// keeps applying a change after the panel's call gives up, so the first
// attempt waits for that apply to land; later ones back off.
var accountRepairDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// accountRepairTimeout bounds one repair attempt.
const accountRepairTimeout = 5 * time.Minute

// AccountRepairer re-sends the current state of accounts whose changes may
// not have reached their node: a push that failed in transport, or a resource
// the orphan scan found missing on the agent. The replay sends current panel
// state, so a change superseded meanwhile is never reapplied. Attempts live
// in memory; the periodic orphan scan schedules a repair again for whatever
// is still missing after a panel restart.
//
// A replay runs mail DNS only for the domains a repair was scheduled with:
// mailboxes whose create, or whose mail DNS, never completed. Running it for
// every mailbox would recreate records the tenant removed since.
type AccountRepairer struct {
	push   func(context.Context, uuid.UUID) error
	logger *slog.Logger

	mu      sync.Mutex
	pending map[uuid.UUID]*accountRepairState

	// afterFunc is time.AfterFunc; tests run attempts synchronously.
	afterFunc func(time.Duration, func())
	delays    []time.Duration
}

type accountRepairState struct {
	queued      bool
	running     bool
	dirty       bool
	mailDomains map[string]bool
	activeDNS   *repairMailDNSDebt
}

type repairMailDNSKey struct{}

// A live mailbox can complete DNS while a replay waits on its delivery turn.
type repairMailDNSDebt struct {
	mu      sync.Mutex
	domains map[string]bool
}

// repairOwesMailDNS reports whether the running repair must configure mail
// DNS for domain.
func repairOwesMailDNS(ctx context.Context, domain string) bool {
	owed, _ := ctx.Value(repairMailDNSKey{}).(*repairMailDNSDebt)
	if owed == nil {
		return false
	}
	owed.mu.Lock()
	defer owed.mu.Unlock()
	return owed.domains[strings.ToLower(domain)]
}

// Replay completion must not clear debt queued separately by a live failure
// while the attempt was running.
func completeRepairMailDNS(ctx context.Context, domain string) {
	owed, _ := ctx.Value(repairMailDNSKey{}).(*repairMailDNSDebt)
	owed.complete(domain)
}

func (d *repairMailDNSDebt) complete(domain string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.domains, strings.ToLower(domain))
}

// A successful live create satisfies all earlier DNS debt for the domain,
// including a stopped retry sequence or an attempt waiting to send it.
func (r *AccountRepairer) completeMailDNS(accountID uuid.UUID, domain string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if state := r.pending[accountID]; state != nil {
		delete(state.mailDomains, strings.ToLower(domain))
		state.activeDNS.complete(domain)
		if !state.queued && len(state.mailDomains) == 0 {
			delete(r.pending, accountID)
		}
	}
}

// NewAccountRepairer builds a repairer that runs push for each account.
func NewAccountRepairer(push func(context.Context, uuid.UUID) error, logger *slog.Logger) *AccountRepairer {
	if logger == nil {
		logger = slog.Default()
	}
	return &AccountRepairer{
		push:      push,
		logger:    logger,
		pending:   make(map[uuid.UUID]*accountRepairState),
		afterFunc: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		delays:    accountRepairDelays,
	}
}

// Schedule queues a repair of accountID, owing mail DNS for mailDomains. An
// account already queued keeps its schedule, so a burst of failures produces
// one repair. A request received during delivery needs another pass, since
// the snapshot may already have been read. Safe on a nil repairer.
func (r *AccountRepairer) Schedule(accountID uuid.UUID, mailDomains ...string) {
	if r == nil || accountID == uuid.Nil {
		return
	}
	r.mu.Lock()
	state := r.pending[accountID]
	if state == nil {
		state = &accountRepairState{}
		r.pending[accountID] = state
	}
	queued := state.queued
	state.queued = true
	state.dirty = state.dirty || state.running
	state.oweMailDNS(mailDomains...)
	r.mu.Unlock()
	if !queued {
		r.after(accountID, 0)
	}
}

func (s *accountRepairState) oweMailDNS(domains ...string) {
	for _, domain := range domains {
		if s.mailDomains == nil {
			s.mailDomains = make(map[string]bool)
		}
		s.mailDomains[strings.ToLower(domain)] = true
	}
}

func (r *AccountRepairer) after(accountID uuid.UUID, attempt int) {
	r.afterFunc(r.delays[attempt], func() { r.attempt(accountID, attempt) })
}

func (r *AccountRepairer) attempt(accountID uuid.UUID, attempt int) {
	r.mu.Lock()
	state := r.pending[accountID]
	state.running = true
	state.dirty = false
	owed := &repairMailDNSDebt{domains: state.mailDomains}
	state.activeDNS = owed
	state.mailDomains = nil
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), accountRepairTimeout)
	err := r.push(context.WithValue(ctx, repairMailDNSKey{}, owed), accountID)
	cancel()
	r.mu.Lock()
	state.running = false
	state.activeDNS = nil
	if err != nil {
		owed.mu.Lock()
		for domain := range owed.domains {
			state.oweMailDNS(domain)
		}
		owed.mu.Unlock()
	}
	next := attempt + 1
	finished := err == nil || errors.Is(err, errAgentPushRejected) || next == len(r.delays)
	if state.dirty && finished {
		next = 0
	} else if finished {
		state.queued = false
		// The scan cannot detect missing DNS for an existing mailbox. Keep
		// unfinished debt for a later repair without extending this sequence.
		if len(state.mailDomains) == 0 {
			delete(r.pending, accountID)
		}
	}
	retry := state.queued
	r.mu.Unlock()
	if retry {
		if err != nil {
			r.logger.Warn("account state repair failed; retrying",
				"account_id", accountID, "attempt", attempt+1, "error", err)
		}
		r.after(accountID, next)
		return
	}
	if err == nil {
		r.logger.Info("account state repaired", "account_id", accountID, "attempt", attempt+1)
		return
	}
	if errors.Is(err, errAgentPushRejected) {
		r.logger.Warn("account state repair rejected; stopping retries",
			"account_id", accountID, "attempt", attempt+1, "error", err)
		return
	}
	r.logger.Error("account state repair gave up; waiting for a new repair request",
		"account_id", accountID, "attempts", len(r.delays), "error", err)
}
