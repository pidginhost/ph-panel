package service_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type fakeTXT struct {
	mu      sync.Mutex
	records map[string][]string
	calls   int
}

func (f *fakeTXT) LookupTXT(_ context.Context, name string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.records[strings.ToLower(name)], nil
}

func (f *fakeTXT) set(name string, values ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[strings.ToLower(name)] = values
}

type ownershipEnv struct {
	*delegationEnv
	txt      *fakeTXT
	panelDom string

	mu       sync.Mutex
	verified []uuid.UUID
}

func newOwnershipEnv(t *testing.T) *ownershipEnv {
	t.Helper()
	e := &ownershipEnv{delegationEnv: newDelegationEnv(t), txt: &fakeTXT{records: map[string][]string{}},
		panelDom: "own-" + uuid.NewString()[:8] + ".example.net"}
	return e
}

func (e *ownershipEnv) start(t *testing.T) *service.DelegationService {
	t.Helper()
	events := service.NewEventDispatcher()
	events.On(service.EventDomainOwnershipVerified, func(_ context.Context, ev service.Event) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.verified = append(e.verified, ev.Domain.ID)
	})
	policy := service.NewDomainNamePolicy(e.db, []string{"panel." + e.panelDom})
	e.svc = service.NewDelegationService(e.db, e.checker, nil).WithOwnership(policy, e.txt, events)
	t.Cleanup(e.svc.Close)
	return e.svc
}

func (e *ownershipEnv) events() []uuid.UUID {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]uuid.UUID(nil), e.verified...)
}

// eventsFor keeps the announcements of one domain: a sweep also checks
// the domains other tests left in the shared database.
func (e *ownershipEnv) eventsFor(id uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, got := range e.events() {
		if got == id {
			out = append(out, got)
		}
	}
	return out
}

func (e *ownershipEnv) named(t *testing.T, accountID uuid.UUID, name string) *models.Domain {
	t.Helper()
	d := &models.Domain{AccountID: accountID, Name: name, Type: models.DomainTypeAddon,
		DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(e.db).Create(t.Context(), d))
	t.Cleanup(func() { _, _ = e.db.Exec("DELETE FROM domains WHERE id = $1", d.ID) })
	return d
}

func (e *ownershipEnv) via(t *testing.T, id uuid.UUID) string {
	t.Helper()
	d, err := repo.NewDomainRepo(e.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	return d.OwnershipVerifiedVia
}

func TestDelegationOwnershipVerifiesPointedAndPartial(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, status := range []string{dnsprobe.DelegationPointed, dnsprobe.DelegationPartial} {
		e := newOwnershipEnv(t)
		e.checker.result = dnsprobe.DelegationResult{Status: status, ObservedNS: []string{"ns1.fleet.test"}}
		accountID := seedBandwidthAccount(t, e.db, 1000, nil)
		d := e.domain(t, accountID)
		svc := e.start(t)

		view, err := svc.Ownership(t.Context(), accountID, d.ID)
		require.NoError(t, err)
		require.False(t, view.Verified)
		require.Equal(t, "_phpanel-verify."+d.Name, view.TXTName)
		require.Equal(t, "phpanel-verify="+d.OwnershipToken, view.TXTValue)

		view, err = svc.VerifyNow(t.Context(), accountID, d.ID)
		require.NoError(t, err)
		require.True(t, view.Verified, status)
		require.Equal(t, models.OwnershipViaDelegation, view.Via)
		require.Equal(t, models.OwnershipViaDelegation, e.via(t, d.ID))
		require.Equal(t, []uuid.UUID{d.ID}, e.events())

		// A later check of a verified domain does not announce it again.
		require.NoError(t, svc.SweepOwnership(t.Context(), true))
		_, err = svc.CheckNow(t.Context(), accountID, d.ID)
		var limited service.ErrRateLimited
		require.ErrorAs(t, err, &limited)
		require.Equal(t, []uuid.UUID{d.ID}, e.eventsFor(d.ID))
	}
}

func TestDelegationOwnershipTXTRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	e.checker.result = dnsprobe.DelegationResult{Status: dnsprobe.DelegationNotPointed, ObservedNS: []string{"ns.elsewhere.test"}}
	accountID := seedBandwidthAccount(t, e.db, 1000, nil)
	wrong := e.domain(t, accountID)
	d := e.domain(t, accountID)
	svc := e.start(t)

	e.txt.set("_phpanel-verify."+wrong.Name, "phpanel-verify="+d.OwnershipToken, "v=spf1 -all")
	view, err := svc.VerifyNow(t.Context(), accountID, wrong.ID)
	require.NoError(t, err)
	require.False(t, view.Verified, "another domain's token proves nothing")
	require.Empty(t, e.events())

	e.txt.set("_phpanel-verify."+d.Name, "v=spf1 -all", " phpanel-verify="+d.OwnershipToken+" ")
	require.NoError(t, svc.SweepOwnership(t.Context(), false))
	require.Eventually(t, func() bool { return e.via(t, d.ID) == models.OwnershipViaTXT }, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, []uuid.UUID{d.ID}, e.events())
	require.Empty(t, e.via(t, wrong.ID))
}

// Without fleet nameservers there is no delegation to compare, but a TXT
// record still verifies, from Check now and from the sweep.
func TestDelegationOwnershipWithoutFleetNameservers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	useFleetNameservers(t)
	accountID := seedBandwidthAccount(t, e.db, 1000, nil)
	manual := e.domain(t, accountID)
	swept := e.domain(t, accountID)
	svc := e.start(t)

	view, err := svc.VerifyNow(t.Context(), accountID, manual.ID)
	require.NoError(t, err)
	require.False(t, view.Verified)
	e.txt.set("_phpanel-verify."+manual.Name, "phpanel-verify="+manual.OwnershipToken)
	e.txt.set("_phpanel-verify."+swept.Name, "phpanel-verify="+swept.OwnershipToken)
	_, err = svc.VerifyNow(t.Context(), accountID, manual.ID)
	var limited service.ErrRateLimited
	require.ErrorAs(t, err, &limited, "Check now keeps its rate limit")

	require.NoError(t, svc.SweepOwnership(t.Context(), false))
	require.Eventually(t, func() bool {
		return e.via(t, manual.ID) == models.OwnershipViaTXT && e.via(t, swept.ID) == models.OwnershipViaTXT
	}, 5*time.Second, 20*time.Millisecond)
	require.Zero(t, e.checker.callsFor(manual.Name)+e.checker.callsFor(swept.Name))
}

// The panel's parent domain, a node's and the fleet nameservers' parents
// are verified only by the owner: neither their delegation nor a TXT record
// in them proves anything about the operator's names below.
func TestDelegationOwnershipNeverVerifiesOperatorNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	label := uuid.NewString()[:8]
	nsParent := "dns-" + label + ".example.org"
	useFleetNameservers(t, "ns1."+nsParent, "ns2."+nsParent)
	nodeParent := "nodes-" + label + ".example.org"
	node := &models.Node{Name: "own-" + label, Hostname: "n1." + nodeParent, IPAddress: "203.0.113.20",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 10,
		AgentURL: "https://agent.example.net:9443", AgentToken: "test"}
	require.NoError(t, repo.NewNodeRepo(e.db).Create(t.Context(), node))
	t.Cleanup(func() { _, _ = e.db.Exec("DELETE FROM nodes WHERE id = $1", node.ID) })
	accountID := seedBandwidthAccount(t, e.db, 1000, nil)
	var reserved []*models.Domain
	for _, name := range []string{e.panelDom, nsParent, nodeParent} {
		d := e.named(t, accountID, name)
		e.txt.set("_phpanel-verify."+name, "phpanel-verify="+d.OwnershipToken)
		reserved = append(reserved, d)
	}
	svc := e.start(t)

	// The fake reports every delegation as pointed.
	for _, d := range reserved {
		view, err := svc.VerifyNow(t.Context(), accountID, d.ID)
		require.NoError(t, err)
		require.False(t, view.Verified, d.Name)
		require.Equal(t, 1, e.checker.callsFor(d.Name))
	}
	for _, d := range reserved {
		require.Empty(t, e.via(t, d.ID), d.Name)
	}
	require.Empty(t, e.events())
}

func TestDelegationOwnershipHidesOtherAccountsDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	owner := seedBandwidthAccount(t, e.db, 1000, nil)
	other := seedBandwidthAccount(t, e.db, 1000, nil)
	d := e.domain(t, owner)
	svc := e.start(t)

	_, err := svc.Ownership(t.Context(), other, d.ID)
	require.ErrorIs(t, err, service.ErrDelegationDomainNotFound)
	_, err = svc.VerifyNow(t.Context(), other, d.ID)
	require.ErrorIs(t, err, service.ErrDelegationDomainNotFound)
	require.Zero(t, e.checker.callsFor(d.Name))
}

func TestOwnershipSweepCoversBacklog(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	useFleetNameservers(t)
	account := seedBandwidthAccount(t, e.db, 1000, nil)
	const total = 1005
	suffix := "." + account.String() + ".example.org"
	_, err := e.db.Exec(`INSERT INTO domains (account_id,name,document_root)
		SELECT $1, n::text || $3, 'public_html'
		FROM generate_series(1,$2) n`, account, total, suffix)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := e.db.Exec("DELETE FROM domains WHERE account_id=$1", account)
		require.NoError(t, err)
	})
	var mu sync.Mutex
	seen := make(map[string]bool)
	txt := txtFunc(func(_ context.Context, name string) ([]string, error) {
		if strings.HasSuffix(name, suffix) {
			mu.Lock()
			seen[name] = true
			mu.Unlock()
		}
		return nil, nil
	})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(service.NewDomainNamePolicy(e.db, nil), txt, nil)
	t.Cleanup(svc.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	require.NoError(t, svc.SweepOwnership(ctx, false))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == total
	}, time.Minute, 20*time.Millisecond)
}

func TestOwnershipCheckReportsLookupFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	e.checker.result = dnsprobe.DelegationResult{Status: dnsprobe.DelegationNotPointed}
	account := seedBandwidthAccount(t, e.db, 1000, nil)
	d := e.domain(t, account)
	txt := txtFunc(func(context.Context, string) ([]string, error) {
		return nil, context.DeadlineExceeded
	})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(service.NewDomainNamePolicy(e.db, nil), txt, nil)
	t.Cleanup(svc.Close)
	_, err := svc.VerifyNow(t.Context(), account, d.ID)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, e.via(t, d.ID))
}

func TestOwnershipRejectsSupersededDelegation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	account := seedBandwidthAccount(t, e.db, 1000, nil)
	d := e.domain(t, account)
	checker := delegationCheckFunc(func(context.Context, string, []string) dnsprobe.DelegationResult {
		useFleetNameservers(t, "ns1.changed.test", "ns2.changed.test")
		bumpFleetRevision(t, e.db)
		return e.checker.result
	})
	svc := service.NewDelegationService(e.db, checker, nil).WithOwnership(service.NewDomainNamePolicy(e.db, nil), e.txt, nil)
	t.Cleanup(svc.Close)
	view, err := svc.VerifyNow(t.Context(), account, d.ID)
	require.NoError(t, err)
	require.False(t, view.Verified)
	require.Empty(t, e.via(t, d.ID))
}

type txtFunc func(context.Context, string) ([]string, error)

func (f txtFunc) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return f(ctx, name)
}

func TestOwnershipRechecksReservationAfterTXT(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	e.checker.result = dnsprobe.DelegationResult{Status: dnsprobe.DelegationNotPointed}
	account := seedBandwidthAccount(t, e.db, 1000, nil)
	d := e.domain(t, account)
	txt := txtFunc(func(context.Context, string) ([]string, error) {
		useFleetNameservers(t, "ns1."+d.Name, "ns2."+d.Name)
		bumpFleetRevision(t, e.db)
		return []string{models.OwnershipTXTPrefix + d.OwnershipToken}, nil
	})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(service.NewDomainNamePolicy(e.db, nil), txt, nil)
	t.Cleanup(svc.Close)
	view, err := svc.VerifyNow(t.Context(), account, d.ID)
	require.NoError(t, err)
	require.False(t, view.Verified)
	require.Empty(t, e.via(t, d.ID))
}

// The upgrade verified every existing domain. One that names an operator
// host loses that, unless an owner verified it since.
func TestOwnershipSweepWithdrawsReservedLegacy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	label := uuid.NewString()[:8]
	nsParent := "dns-" + label + ".example.org"
	useFleetNameservers(t, "ns1."+nsParent, "ns2."+nsParent)
	accountID := seedBandwidthAccount(t, e.db, 1000, nil)
	mark := func(d *models.Domain, via string) {
		_, err := e.db.Exec(`UPDATE domains SET ownership_verified_at = NOW(), ownership_verified_via = $2 WHERE id = $1`, d.ID, via)
		require.NoError(t, err)
	}
	panel := e.named(t, accountID, e.panelDom)
	mark(panel, models.OwnershipViaLegacy)
	fleet := e.named(t, accountID, nsParent)
	mark(fleet, models.OwnershipViaLegacy)
	plain := e.named(t, accountID, "plain-"+label+".example.org")
	mark(plain, models.OwnershipViaLegacy)
	confirmed := e.named(t, accountID, "ns1."+nsParent)
	mark(confirmed, models.OwnershipViaOwner)

	events := service.NewEventDispatcher()
	var mu sync.Mutex
	var updated []uuid.UUID
	events.On(service.EventDomainOwnershipWithdrawn, func(_ context.Context, ev service.Event) {
		mu.Lock()
		defer mu.Unlock()
		updated = append(updated, ev.Domain.ID)
	})
	policy := service.NewDomainNamePolicy(e.db, []string{"panel." + e.panelDom})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(policy, e.txt, events)
	t.Cleanup(svc.Close)

	require.NoError(t, svc.SweepOwnership(t.Context(), false))
	require.Equal(t, models.OwnershipViaLegacy, e.via(t, panel.ID), "only the hourly pass reviews old domains")

	require.NoError(t, svc.SweepOwnership(t.Context(), true))
	require.Empty(t, e.via(t, panel.ID))
	require.Empty(t, e.via(t, fleet.ID))
	require.Equal(t, models.OwnershipViaLegacy, e.via(t, plain.ID))
	require.Equal(t, models.OwnershipViaOwner, e.via(t, confirmed.ID))
	mu.Lock()
	require.ElementsMatch(t, []uuid.UUID{panel.ID, fleet.ID}, updated)
	mu.Unlock()
}

type reservationFunc func(context.Context, string) (bool, error)

func (f reservationFunc) OperatorReserved(ctx context.Context, name string) (bool, error) {
	return f(ctx, name)
}

func TestOwnershipSweepContinuesAfterLegacyError(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	useFleetNameservers(t)
	account := seedBandwidthAccount(t, e.db, 1000, nil)
	old := e.domain(t, account)
	e.txt.set(models.OwnershipTXTLabel+"."+old.Name, models.OwnershipTXTPrefix+old.OwnershipToken)
	_, err := e.db.Exec("UPDATE domains SET created_at = NOW() - INTERVAL '31 days' WHERE id = $1", old.ID)
	require.NoError(t, err)
	first := e.domain(t, account)
	second := e.domain(t, account)
	if first.ID.String() > second.ID.String() {
		first, second = second, first
	}
	_, err = e.db.Exec("UPDATE domains SET ownership_verified_at = NOW(), ownership_verified_via = 'legacy' WHERE id IN ($1, $2)", first.ID, second.ID)
	require.NoError(t, err)
	checkingOld := make(chan struct{})
	signal := sync.OnceFunc(func() { close(checkingOld) })
	policy := reservationFunc(func(ctx context.Context, name string) (bool, error) {
		switch name {
		case old.Name:
			signal()
		case first.Name:
			select {
			case <-checkingOld:
				return false, context.DeadlineExceeded
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		return name == second.Name, nil
	})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(policy, e.txt, nil)
	t.Cleanup(svc.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.ErrorIs(t, svc.SweepOwnership(ctx, true), context.DeadlineExceeded)
	require.NoError(t, ctx.Err(), "a blocked legacy lookup must not stall the queue")
	require.Equal(t, models.OwnershipViaLegacy, e.via(t, first.ID))
	require.Empty(t, e.via(t, second.ID), "a failed lookup must not block later withdrawals")
	require.Eventually(t, func() bool {
		return e.via(t, old.ID) == models.OwnershipViaTXT
	}, 5*time.Second, 20*time.Millisecond, "older domains still need their hourly check")
}

func TestOwnershipSweepPushesWithdrawnDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	e := newOwnershipEnv(t)
	useFleetNameservers(t)
	account := seedAccountOnNode(t, seedNode(t, e.db))
	id := seedDomainForAccount(t, account, e.panelDom)
	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(e.db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, e.db, nil, quietLogger())
	hooks.WithSpawn(service.InlineSpawn(nil))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	policy := service.NewDomainNamePolicy(e.db, []string{"panel." + e.panelDom})
	svc := service.NewDelegationService(e.db, e.checker, nil).WithOwnership(policy, e.txt, events)
	t.Cleanup(svc.Close)

	require.NoError(t, svc.SweepOwnership(t.Context(), true))
	require.Empty(t, e.via(t, id))
	requests := stub.snapshotRequests()
	require.Len(t, requests, 1)
	req := requests[0]
	require.Equal(t, account.String(), req.TenantId)
	require.Equal(t, agentv1.ChangeType_UPDATE, req.Type)
	domain := req.GetDomain()
	require.NotNil(t, domain)
	require.Equal(t, e.panelDom, domain.Name)
	require.Equal(t, "/srv/home", domain.DocumentRoot)
	require.True(t, domain.MailUnverified)
	require.Equal(t, agentv1.MailRouting_MAIL_ROUTING_REMOTE, domain.MailRouting)
}
