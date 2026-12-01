package service

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Every tenant action fans out to the account's endpoints, and a slow or dead
// endpoint holds each delivery for seconds. One goroutine per delivery let a
// single account grow the panel's goroutine count without bound; the
// scheduler caps how many of one account's deliveries run at once, and a
// backlog on one account must not keep another account's deliveries waiting.
func TestWebhookSchedulerRunsAtMostAFewDeliveriesPerAccount(t *testing.T) {
	h := newSchedulerHarness(t)
	a, b := uuid.New(), uuid.New()

	for range 30 {
		require.True(t, h.submit(a))
	}
	h.waitRunning(t, a, webhookWorkersPerAccount)

	for range 10 {
		require.True(t, h.submit(b))
	}
	h.waitRunning(t, b, webhookWorkersPerAccount)

	h.releaseAll(t)
	require.EqualValues(t, 40, h.finished.Load())
	require.EqualValues(t, webhookWorkersPerAccount, h.peakFor(a))
	require.EqualValues(t, webhookWorkersPerAccount, h.peakFor(b))
}

func TestWebhookSchedulerCapsWorkersAcrossAccounts(t *testing.T) {
	h := newSchedulerHarness(t)
	accounts := webhookMaxRunning/webhookWorkersPerAccount + 2
	for range accounts {
		account := uuid.New()
		for range webhookWorkersPerAccount + 1 {
			require.True(t, h.submit(account))
		}
	}
	require.Eventually(t, func() bool { return h.running.Load() == webhookMaxRunning }, 5*time.Second, time.Millisecond)

	h.releaseAll(t)
	require.EqualValues(t, accounts*(webhookWorkersPerAccount+1), h.finished.Load())
	require.EqualValues(t, webhookMaxRunning, h.peakWorkers.Load(),
		"workers are the goroutines; they must never outnumber the running cap")
}

// With every worker busy, an account that has been waiting gets the next free
// worker ahead of accounts that already have deliveries running. Without the
// rotation a worker would keep draining its own account's backlog and a
// newcomer would wait for all of it.
func TestWebhookSchedulerServesAccountsInTurn(t *testing.T) {
	h := newSchedulerHarness(t)
	for range webhookMaxRunning / webhookWorkersPerAccount {
		account := uuid.New()
		for range 50 {
			require.True(t, h.submit(account))
		}
	}
	require.Eventually(t, func() bool { return h.running.Load() == webhookMaxRunning }, 5*time.Second, time.Millisecond)

	newcomer := uuid.New()
	require.True(t, h.submit(newcomer))
	require.Zero(t, h.startedFor(newcomer), "every worker is busy")

	h.releaseOne()
	require.Eventually(t, func() bool { return h.startedFor(newcomer) == 1 }, 5*time.Second, time.Millisecond,
		"the first free worker goes to the account that has been waiting")

	h.releaseAll(t)
}

func TestWebhookSchedulerRefusesPastThePendingCaps(t *testing.T) {
	h := newSchedulerHarness(t)
	accounts := make([]uuid.UUID, webhookMaxPending/webhookMaxPendingPerAccount+1)
	for i := range accounts {
		accounts[i] = uuid.New()
	}

	for range webhookMaxPendingPerAccount {
		require.True(t, h.submit(accounts[0]))
	}
	require.False(t, h.submit(accounts[0]), "one account's backlog is capped")

	for _, account := range accounts[1 : len(accounts)-1] {
		for range webhookMaxPendingPerAccount {
			require.True(t, h.submit(account))
		}
	}
	require.False(t, h.submit(accounts[len(accounts)-1]), "the panel-wide backlog is capped")

	h.releaseAll(t)
	require.EqualValues(t, webhookMaxPending, h.finished.Load())

	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	require.Zero(t, h.s.pending)
	require.Zero(t, h.s.workers)
	require.Empty(t, h.s.queues, "a drained account must not linger in the scheduler")
}

// InlineSpawn runs each worker on the caller's goroutine. The scheduler has to
// cope, because phpanelctl and the tests wire the dispatcher that way.
func TestWebhookSchedulerDrainsWithInlineSpawn(t *testing.T) {
	s := newWebhookScheduler(InlineSpawn(nil))
	var ran int
	for range 5 {
		require.True(t, s.submit(uuid.New(), func() { ran++ }))
	}
	require.Equal(t, 5, ran)
	require.Zero(t, s.workers)
	require.Empty(t, s.queues)
}

type schedulerHarness struct {
	s           *webhookScheduler
	gate        chan struct{}
	all         sync.WaitGroup
	running     atomic.Int32
	finished    atomic.Int32
	workers     atomic.Int32
	peakWorkers atomic.Int32

	mu      sync.Mutex
	started map[uuid.UUID]int
	current map[uuid.UUID]int
	peak    map[uuid.UUID]int
}

func newSchedulerHarness(t *testing.T) *schedulerHarness {
	h := &schedulerHarness{
		gate:    make(chan struct{}),
		started: map[uuid.UUID]int{},
		current: map[uuid.UUID]int{},
		peak:    map[uuid.UUID]int{},
	}
	h.s = newWebhookScheduler(func(fn func()) {
		raise(&h.peakWorkers, h.workers.Add(1))
		go func() {
			defer h.workers.Add(-1)
			fn()
		}()
	})
	t.Cleanup(func() { h.releaseAll(t) })
	return h
}

// submit queues a job that blocks until released, recording how many of the
// account's jobs are running at once.
func (h *schedulerHarness) submit(account uuid.UUID) bool {
	h.all.Add(1)
	ok := h.s.submit(account, func() {
		defer h.all.Done()
		h.running.Add(1)
		h.mu.Lock()
		h.started[account]++
		h.current[account]++
		h.peak[account] = max(h.peak[account], h.current[account])
		h.mu.Unlock()

		<-h.gate

		h.mu.Lock()
		h.current[account]--
		h.mu.Unlock()
		h.running.Add(-1)
		h.finished.Add(1)
	})
	if !ok {
		h.all.Done()
	}
	return ok
}

func (h *schedulerHarness) waitRunning(t *testing.T, account uuid.UUID, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.current[account] == want
	}, 5*time.Second, time.Millisecond)
	// A cap that is only reached, never held, would pass the wait above.
	// Give the scheduler a moment to overshoot before trusting the peak.
	time.Sleep(20 * time.Millisecond)
	require.Equal(t, want, h.peakFor(account))
}

func (h *schedulerHarness) releaseOne() { h.gate <- struct{}{} }

func (h *schedulerHarness) releaseAll(t *testing.T) {
	t.Helper()
	select {
	case <-h.gate:
	default:
		close(h.gate)
	}
	h.all.Wait()
	require.Eventually(t, func() bool { return h.workers.Load() == 0 }, 5*time.Second, time.Millisecond)
}

func (h *schedulerHarness) peakFor(account uuid.UUID) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peak[account]
}

func (h *schedulerHarness) startedFor(account uuid.UUID) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.started[account]
}

func raise(peak *atomic.Int32, n int32) {
	for {
		old := peak.Load()
		if n <= old || peak.CompareAndSwap(old, n) {
			return
		}
	}
}
