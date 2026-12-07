package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// fakeDelegationChecker answers every check with result and records calls
// and the most checks it saw running at once.
type fakeDelegationChecker struct {
	result dnsprobe.DelegationResult
	delay  time.Duration

	mu        sync.Mutex
	calls     map[string]int
	expected  []string
	active    int
	maxActive int
}

func (f *fakeDelegationChecker) Check(_ context.Context, domain string, expected []string) dnsprobe.DelegationResult {
	f.mu.Lock()
	f.calls[domain]++
	f.expected = expected
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	f.mu.Unlock()
	time.Sleep(f.delay)
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return f.result
}

func (f *fakeDelegationChecker) callsFor(domain string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[domain]
}

type delegationEnv struct {
	db      *sql.DB
	checker *fakeDelegationChecker
	svc     *service.DelegationService
}

func newDelegationEnv(t *testing.T) *delegationEnv {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	return &delegationEnv{db: db, checker: &fakeDelegationChecker{
		result: dnsprobe.DelegationResult{Status: dnsprobe.DelegationPointed, ObservedNS: []string{"ns1.fleet.test", "ns2.fleet.test"}},
		calls:  map[string]int{},
	}}
}

// start builds the service; call it after creating fixtures so its workers
// stop before the fixtures are deleted.
func (e *delegationEnv) start(t *testing.T) *service.DelegationService {
	e.svc = service.NewDelegationService(e.db, e.checker, nil)
	t.Cleanup(e.svc.Close)
	return e.svc
}

func (e *delegationEnv) domain(t *testing.T, accountID uuid.UUID) *models.Domain {
	t.Helper()
	d := &models.Domain{
		AccountID: accountID, Name: "deleg-" + uuid.NewString()[:8] + ".example.com",
		Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(e.db).Create(t.Context(), d))
	t.Cleanup(func() { _, _ = e.db.Exec("DELETE FROM domains WHERE id = $1", d.ID) })
	return d
}

func (e *delegationEnv) waitFresh(t *testing.T, accountID, domainID uuid.UUID) service.DelegationView {
	t.Helper()
	var view service.DelegationView
	require.Eventually(t, func() bool {
		var err error
		view, err = e.svc.Get(t.Context(), accountID, domainID)
		require.NoError(t, err)
		return !view.Stale
	}, 5*time.Second, 20*time.Millisecond)
	return view
}

func bumpFleetRevision(t *testing.T, db *sql.DB) {
	t.Helper()
	var raw string
	require.NoError(t, db.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, service.FleetNameserversKey).Scan(&raw))
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &doc))
	doc["revision"] = doc["revision"].(float64) + 1
	out, err := json.Marshal(doc)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE system_settings SET value = $2 WHERE key = $1`, service.FleetNameserversKey, string(out))
	require.NoError(t, err)
}

func TestDelegationServiceCachesPerRevisionForFiveMinutes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	d := env.domain(t, accountID)
	svc := env.start(t)

	view, err := svc.Get(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.True(t, view.Stale)
	require.Equal(t, dnsprobe.DelegationUnknown, view.Status)
	require.Nil(t, view.CheckedAt)

	view = env.waitFresh(t, accountID, d.ID)
	require.Equal(t, d.ID, view.DomainID)
	require.Equal(t, d.Name, view.Name)
	require.Equal(t, dnsprobe.DelegationPointed, view.Status)
	require.Equal(t, []string{"ns1.fleet.test", "ns2.fleet.test"}, view.ObservedNS)
	require.NotNil(t, view.CheckedAt)
	require.Equal(t, []string{"ns1.fleet.test.", "ns2.fleet.test."}, env.checker.expected)

	// A cache hit within five minutes does not check again.
	for range 3 {
		view, err = svc.Get(t.Context(), accountID, d.ID)
		require.NoError(t, err)
		require.False(t, view.Stale)
	}
	require.Equal(t, 1, env.checker.callsFor(d.Name))

	// A new settings revision misses the cache but still serves the row.
	bumpFleetRevision(t, env.db)
	view, err = svc.Get(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.True(t, view.Stale)
	require.Equal(t, dnsprobe.DelegationPointed, view.Status)
	env.waitFresh(t, accountID, d.ID)
	require.Equal(t, 2, env.checker.callsFor(d.Name))

	// So does a row older than five minutes.
	_, err = env.db.Exec(`UPDATE domain_delegation_checks SET checked_at = now() - interval '301 seconds' WHERE domain_id = $1`, d.ID)
	require.NoError(t, err)
	view, err = svc.Get(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.True(t, view.Stale)
	env.waitFresh(t, accountID, d.ID)
	require.Equal(t, 3, env.checker.callsFor(d.Name))
}

func TestDelegationServiceCachesUnknownOutcomes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	env.checker.result = dnsprobe.DelegationResult{Status: dnsprobe.DelegationUnknown, Error: "timed out"}
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	d := env.domain(t, accountID)
	svc := env.start(t)

	view, err := svc.CheckNow(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.False(t, view.Stale)
	require.Equal(t, dnsprobe.DelegationUnknown, view.Status)
	require.Equal(t, "timed out", view.Error)
	require.Equal(t, []string{}, view.ObservedNS)

	view, err = svc.Get(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.False(t, view.Stale)
	require.Equal(t, 1, env.checker.callsFor(d.Name))
}

func TestDelegationServiceLimitsManualChecksPerDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	d := env.domain(t, accountID)
	svc := env.start(t)

	view, err := svc.CheckNow(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.Equal(t, dnsprobe.DelegationPointed, view.Status)
	require.False(t, view.Stale)

	view, err = svc.CheckNow(t.Context(), accountID, d.ID)
	var limited service.ErrRateLimited
	require.ErrorAs(t, err, &limited)
	require.Greater(t, limited.RetryAfter, time.Duration(0))
	require.LessOrEqual(t, limited.RetryAfter, time.Minute)
	require.Equal(t, dnsprobe.DelegationPointed, view.Status, "a limited check still returns the cached row")
	require.Equal(t, 1, env.checker.callsFor(d.Name))

	// The window is a minute from the last manual check.
	_, err = env.db.Exec(`UPDATE domain_delegation_checks SET manual_checked_at = now() - interval '61 seconds' WHERE domain_id = $1`, d.ID)
	require.NoError(t, err)
	_, err = svc.CheckNow(t.Context(), accountID, d.ID)
	require.NoError(t, err)
	require.Equal(t, 2, env.checker.callsFor(d.Name))
}

func TestDelegationServiceLimitsManualChecksPerAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	var domains []*models.Domain
	for range 11 {
		domains = append(domains, env.domain(t, accountID))
	}
	otherAccount := seedBandwidthAccount(t, env.db, 1000, nil)
	other := env.domain(t, otherAccount)
	svc := env.start(t)

	for _, d := range domains[:10] {
		_, err := svc.CheckNow(t.Context(), accountID, d.ID)
		require.NoError(t, err)
	}
	_, err := svc.CheckNow(t.Context(), accountID, domains[10].ID)
	var limited service.ErrRateLimited
	require.ErrorAs(t, err, &limited)
	require.Greater(t, limited.RetryAfter, time.Duration(0))
	require.LessOrEqual(t, limited.RetryAfter, time.Minute)
	require.Zero(t, env.checker.callsFor(domains[10].Name))

	// Another account has its own budget.
	_, err = svc.CheckNow(t.Context(), otherAccount, other.ID)
	require.NoError(t, err)
}

func TestDelegationServiceHidesOtherAccountsDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	owner := seedBandwidthAccount(t, env.db, 1000, nil)
	intruder := seedBandwidthAccount(t, env.db, 1000, nil)
	d := env.domain(t, owner)
	svc := env.start(t)

	_, err := svc.Get(t.Context(), intruder, d.ID)
	require.ErrorIs(t, err, service.ErrDelegationDomainNotFound)
	_, err = svc.CheckNow(t.Context(), intruder, d.ID)
	require.ErrorIs(t, err, service.ErrDelegationDomainNotFound)
	_, err = svc.Get(t.Context(), owner, uuid.New())
	require.ErrorIs(t, err, service.ErrDelegationDomainNotFound)
	views, err := svc.ListForAccount(t.Context(), intruder)
	require.NoError(t, err)
	require.Empty(t, views)

	svc.Close()
	require.Zero(t, env.checker.callsFor(d.Name))
}

func TestDelegationServiceListRefreshesWithFourWorkers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	env.checker.delay = 50 * time.Millisecond
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	var domains []*models.Domain
	for range 9 {
		domains = append(domains, env.domain(t, accountID))
	}
	svc := env.start(t)

	views, err := svc.ListForAccount(t.Context(), accountID)
	require.NoError(t, err)
	require.Len(t, views, 9)
	for _, v := range views {
		require.True(t, v.Stale)
	}
	// A second render while the first refresh runs queues nothing new.
	_, err = svc.ListForAccount(t.Context(), accountID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		views, err := svc.ListForAccount(t.Context(), accountID)
		require.NoError(t, err)
		for _, v := range views {
			if v.Stale {
				return false
			}
		}
		return true
	}, 5*time.Second, 20*time.Millisecond)
	for _, d := range domains {
		require.Equal(t, 1, env.checker.callsFor(d.Name), d.Name)
	}
	env.checker.mu.Lock()
	defer env.checker.mu.Unlock()
	require.Equal(t, 4, env.checker.maxActive)
}

func TestDelegationServiceNeedsFleetNameservers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	useFleetNameservers(t)
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	d := env.domain(t, accountID)
	svc := env.start(t)

	_, err := svc.Get(t.Context(), accountID, d.ID)
	require.True(t, errors.Is(err, service.ErrFleetNameserversUnset), err)
	_, err = svc.CheckNow(t.Context(), accountID, d.ID)
	require.ErrorIs(t, err, service.ErrFleetNameserversUnset)
	_, err = svc.ListForAccount(t.Context(), accountID)
	require.ErrorIs(t, err, service.ErrFleetNameserversUnset)
}

type delegationCheckFunc func(context.Context, string, []string) dnsprobe.DelegationResult

func (f delegationCheckFunc) Check(ctx context.Context, name string, expected []string) dnsprobe.DelegationResult {
	return f(ctx, name, expected)
}

func TestDelegationServiceQueuedRefreshKeepsManualResult(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newDelegationEnv(t)
	accountID := seedBandwidthAccount(t, env.db, 1000, nil)
	blockers := make(map[string]bool)
	var first, last []*models.Domain
	for range 4 {
		d := env.domain(t, accountID)
		blockers[d.Name] = true
		first = append(first, d)
		last = append(last, env.domain(t, accountID))
	}
	target := env.domain(t, accountID)
	started := make(chan struct{}, 4)
	tailStarted := make(chan struct{}, 4)
	release := make(chan struct{})
	checker := delegationCheckFunc(func(ctx context.Context, name string, expected []string) dnsprobe.DelegationResult {
		result := env.checker.Check(ctx, name, expected)
		if name == target.Name {
			return result
		}
		if blockers[name] {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		} else {
			tailStarted <- struct{}{}
			<-ctx.Done()
		}
		return result
	})
	svc := service.NewDelegationService(env.db, checker, nil)
	t.Cleanup(svc.Close)
	wait := func(ch <-chan struct{}) {
		t.Helper()
		for range 4 {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatal("delegation workers did not reach the barrier")
			}
		}
	}
	for _, d := range first {
		_, err := svc.Get(t.Context(), accountID, d.ID)
		require.NoError(t, err)
	}
	wait(started)
	_, err := svc.Get(t.Context(), accountID, target.ID)
	require.NoError(t, err)
	manual, err := svc.CheckNow(t.Context(), accountID, target.ID)
	require.NoError(t, err)
	require.False(t, manual.Stale)
	for _, d := range last {
		_, err := svc.Get(t.Context(), accountID, d.ID)
		require.NoError(t, err)
	}
	close(release)
	// All four workers have passed the queued target before this barrier.
	wait(tailStarted)
	require.Equal(t, 1, env.checker.callsFor(target.Name))
	view, err := svc.Get(t.Context(), accountID, target.ID)
	require.NoError(t, err)
	require.Equal(t, manual.CheckedAt, view.CheckedAt)
}
