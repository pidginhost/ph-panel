package service

import (
	"sync"

	"github.com/google/uuid"
)

// Delivery limits. Every tenant action fans out to the account's endpoints
// plus the panel-wide ones, and each delivery to a slow or dead target holds
// a worker for up to three attempts. The scheduler keeps that work bounded:
// a burst queues instead of spawning, one account never holds more than a
// few workers, and a backlog past the pending caps is refused and recorded
// rather than held in memory.
const (
	// webhookWorkersPerAccount is how many of one account's deliveries run
	// at once, so a tenant with a slow endpoint mostly delays itself.
	webhookWorkersPerAccount = 4
	// webhookMaxRunning is how many deliveries run at once across all
	// accounts. Workers are goroutines, so this is also the goroutine bound.
	webhookMaxRunning = 32
	// webhookMaxPendingPerAccount caps one account's queued and running
	// deliveries: enough for a bulk import's burst, small enough that one
	// tenant cannot fill the panel-wide queue.
	webhookMaxPendingPerAccount = 1000
	// webhookMaxPending caps queued and running deliveries across accounts.
	webhookMaxPending = 10000
)

// webhookScheduler runs delivery jobs on a bounded set of workers, taking
// accounts in turn so a backlog on one account does not starve another.
type webhookScheduler struct {
	spawn func(func())

	mu      sync.Mutex
	queues  map[uuid.UUID]*webhookAccountQueue
	ready   []uuid.UUID // accounts with a queued job and a free worker slot, oldest first
	workers int
	pending int
}

type webhookAccountQueue struct {
	jobs    []func()
	active  int // jobs taken by a worker and not yet finished
	pending int // queued plus active
	inReady bool
}

func newWebhookScheduler(spawn func(func())) *webhookScheduler {
	return &webhookScheduler{spawn: spawn, queues: map[uuid.UUID]*webhookAccountQueue{}}
}

// submit queues job for account and starts a worker when one is free. It
// returns false, without queueing, when the account or the panel is at its
// pending cap.
func (s *webhookScheduler) submit(account uuid.UUID, job func()) bool {
	s.mu.Lock()
	q := s.queues[account]
	if q == nil {
		q = &webhookAccountQueue{}
	}
	if s.pending >= webhookMaxPending || q.pending >= webhookMaxPendingPerAccount {
		s.mu.Unlock()
		return false
	}
	s.queues[account] = q
	q.jobs = append(q.jobs, job)
	q.pending++
	s.pending++
	s.markReadyLocked(account, q)

	var (
		next    func()
		owner   uuid.UUID
		startup bool
	)
	if s.workers < webhookMaxRunning {
		owner, next, startup = s.claimLocked()
		if startup {
			s.workers++
		}
	}
	s.mu.Unlock()

	if startup {
		s.spawn(func() { s.work(owner, next) })
	}
	return true
}

// work runs job, then keeps claiming the next account's job in turn until
// nothing is claimable. A job an account cannot start yet, because its
// workers are all busy, is picked up by one of those workers when it
// finishes, so exiting here never strands work.
func (s *webhookScheduler) work(account uuid.UUID, job func()) {
	for {
		job()

		s.mu.Lock()
		q := s.queues[account]
		q.active--
		q.pending--
		s.pending--
		if q.pending == 0 {
			delete(s.queues, account)
		} else {
			s.markReadyLocked(account, q)
		}
		var ok bool
		account, job, ok = s.claimLocked()
		if !ok {
			s.workers--
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}

// claimLocked takes the next job from the account that has waited longest
// for a worker, and puts that account back at the end of the line if it has
// more it can start.
func (s *webhookScheduler) claimLocked() (uuid.UUID, func(), bool) {
	if len(s.ready) == 0 {
		return uuid.Nil, nil, false
	}
	account := s.ready[0]
	s.ready = s.ready[1:]
	q := s.queues[account]
	q.inReady = false
	job := q.jobs[0]
	q.jobs[0] = nil
	q.jobs = q.jobs[1:]
	q.active++
	s.markReadyLocked(account, q)
	return account, job, true
}

// markReadyLocked is the only way into the ready line, and it admits an
// account only with a queued job and a free worker slot. While the account
// waits there, a submit can only add jobs and a finishing job can only free a
// slot; the claim that removes it is the only thing that takes either away.
// So every account in the line can start a job when it reaches the front.
func (s *webhookScheduler) markReadyLocked(account uuid.UUID, q *webhookAccountQueue) {
	if q.inReady || len(q.jobs) == 0 || q.active >= webhookWorkersPerAccount {
		return
	}
	q.inReady = true
	s.ready = append(s.ready, account)
}
