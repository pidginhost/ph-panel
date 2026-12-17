package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func resourceEventFixture(t *testing.T) (*sql.DB, uuid.UUID, uuid.UUID) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.Ping())
	node, user, account, domain := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	_, err = db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address) VALUES ($1, $2, $2, '192.0.2.10')`, node, node.String())
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir) VALUES ($1, $2, $2, $3, 'example.com', '/home/test')`, account, user, node)
	require.NoError(t, err)
	// A domain that predates ownership verification: verified as legacy.
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, document_root, ownership_verified_at, ownership_verified_via)
		VALUES ($1, $2, $3, '/home/test/public_html', NOW(), 'legacy')`, domain, account, domain.String()+".example.com")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id=$1`, account)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM users WHERE id=$1`, user)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM nodes WHERE id=$1`, node)
		require.NoError(t, err)
	})
	return db, account, domain
}

func TestResourceEventsIgnoreDeletedIncarnations(t *testing.T) {
	for _, kind := range []string{"mailbox", "subdomain"} {
		t.Run(kind, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			pusher := &statusPushRecorder{}
			var jobs []func()
			hooks := &AgentPushHooks{
				pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
				logger: slog.Default(), pushTimeout: time.Second,
				spawn: func(fn func()) { jobs = append(jobs, fn) },
			}
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			if kind == "mailbox" {
				emails := repo.NewEmailAccountRepo(db)
				old := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "old-password", Status: models.EmailStatusActive}
				require.NoError(t, emails.Create(t.Context(), old))
				events.Emit(t.Context(), Event{Type: EventEmailCreated, AccountID: account, Email: old})
				events.Emit(t.Context(), Event{Type: EventEmailUpdated, AccountID: account, Email: old})
				require.NoError(t, emails.Delete(t.Context(), old.ID))
				events.Emit(t.Context(), Event{Type: EventEmailDeleted, AccountID: account, Email: old})
				live := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "new-password", Status: models.EmailStatusActive}
				require.NoError(t, NewLimitChecker(db).AddEmailAccount(t.Context(), live))
				events.Emit(t.Context(), Event{Type: EventEmailCreated, AccountID: account, Email: live})
			} else {
				subs := repo.NewSubdomainRepo(db)
				old := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "old-root", Status: models.DomainStatusActive}
				require.NoError(t, subs.Create(t.Context(), old))
				events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: old})
				require.NoError(t, subs.Delete(t.Context(), old.ID))
				events.Emit(t.Context(), Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: old})
				live := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "new-root", Status: models.DomainStatusActive}
				require.NoError(t, NewLimitChecker(db).AddSubdomain(t.Context(), live))
				events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: live})
			}
			// Deliver the replacement first, then all outstanding work for the
			// old row. Neither credentials nor the new vhost may be overwritten.
			for i := len(jobs) - 1; i >= 0; i-- {
				jobs[i]()
			}
			require.Len(t, pusher.requests, 1)
			require.Equal(t, agentv1.ChangeType_CREATE, pusher.requests[0].Type)
			if kind == "mailbox" {
				require.Equal(t, "new-password", pusher.requests[0].GetEmail().PasswordHash)
			} else {
				require.Equal(t, "new-root", pusher.requests[0].GetSubdomain().DocumentRoot)
			}
		})
	}
}

func TestForwarderCreateChecksCurrentRowAndParent(t *testing.T) {
	for _, removed := range []string{"none", "forwarder", "domain"} {
		t.Run(removed, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			parent, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
			require.NoError(t, err)
			forwarders := repo.NewEmailForwarderRepo(db)
			fwd := &models.EmailForwarder{AccountID: account, DomainID: domain,
				Source: "sales@" + parent.Name, Destination: "ops@example.com"}
			require.NoError(t, forwarders.Create(t.Context(), fwd))
			pusher := &statusPushRecorder{}
			var jobs []func()
			hooks := &AgentPushHooks{
				pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
				logger: slog.Default(), pushTimeout: time.Second,
				spawn: func(fn func()) { jobs = append(jobs, fn) },
			}
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			events.Emit(t.Context(), Event{Type: EventEmailForwarderCreated, AccountID: account, Forwarder: fwd})
			require.Len(t, jobs, 1)
			switch removed {
			case "forwarder":
				require.NoError(t, forwarders.Delete(t.Context(), fwd.ID))
			case "domain":
				require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
			}
			jobs[0]()
			if removed != "none" {
				require.Empty(t, pusher.requests, "a delayed create must not restore removed mail routing")
				return
			}
			require.Len(t, pusher.requests, 1)
			require.Equal(t, agentv1.ChangeType_CREATE, pusher.requests[0].Type)
			require.Equal(t, fwd.Source, pusher.requests[0].GetForwarder().Source)
			require.Equal(t, fwd.Destination, pusher.requests[0].GetForwarder().Destination)
		})
	}
}

// Domain removal soft-deletes the domain's mailboxes and subdomains with
// it. Their DELETEs must still reach the node, unless the account has since
// re-added the domain and recreated the same name.
func TestResourceDeletesFollowDomainRemoval(t *testing.T) {
	for _, kind := range []string{"mailbox", "subdomain"} {
		t.Run(kind, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			pusher := &statusPushRecorder{}
			hooks := &AgentPushHooks{
				pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
				logger: slog.Default(), pushTimeout: time.Second,
				spawn: func(fn func()) { fn() },
			}
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			var name string
			require.NoError(t, db.QueryRow(`SELECT name FROM domains WHERE id=$1`, domain).Scan(&name))
			create := func(domainID uuid.UUID) Event {
				if kind == "mailbox" {
					email := &models.EmailAccount{AccountID: account, DomainID: domainID, LocalPart: "alice", PasswordHash: "x", Status: models.EmailStatusActive}
					require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
					return Event{Type: EventEmailDeleted, AccountID: account, Email: email}
				}
				sub := &models.Subdomain{AccountID: account, DomainID: domainID, Prefix: "blog", DocumentRoot: "root", Status: models.DomainStatusActive}
				require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))
				return Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: sub}
			}

			old := create(domain)
			if kind == "mailbox" {
				require.NoError(t, repo.NewEmailAccountRepo(db).Delete(t.Context(), old.Email.ID))
			} else {
				require.NoError(t, repo.NewSubdomainRepo(db).Delete(t.Context(), old.Subdomain.ID))
			}
			require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
			events.Emit(t.Context(), old)
			require.Len(t, pusher.requests, 1, "the removed domain's child must be deleted on the node")
			require.Equal(t, agentv1.ChangeType_DELETE, pusher.requests[0].Type)
			if kind == "mailbox" {
				require.Equal(t, "alice@"+name, pusher.requests[0].GetEmail().GetAddress())
			} else {
				require.Equal(t, "blog."+name, pusher.requests[0].GetSubdomain().GetName())
			}

			readded := uuid.New()
			_, err := db.Exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/home/test/public_html')`, readded, account, name)
			require.NoError(t, err)
			create(readded)
			events.Emit(t.Context(), old)
			require.Len(t, pusher.requests, 1, "a delayed delete must not remove the recreated resource")
		})
	}
}

// Agent pushes started under OrderedAgentPushes run as one background job
// in the order they were started. Domain removal relies on it to reach the
// node with the domain's children before the domain.
func TestOrderedAgentPushesKeepStartOrder(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := &AgentPushHooks{
		pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: time.Second,
		spawn: func(fn func()) { jobs = append(jobs, fn) },
	}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "x", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	sub := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "root", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))
	require.NoError(t, repo.NewEmailAccountRepo(db).Delete(t.Context(), email.ID))
	require.NoError(t, repo.NewSubdomainRepo(db).Delete(t.Context(), sub.ID))
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
	removed, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)

	ctx, run := OrderedAgentPushes(t.Context())
	events.Emit(ctx, Event{Type: EventEmailForwarderDeleted, AccountID: account, Forwarder: &models.EmailForwarder{
		ID: uuid.New(), AccountID: account, DomainID: domain, Source: "sales@" + removed.Name, Destination: "ops@example.com",
	}})
	events.Emit(ctx, Event{Type: EventEmailDeleted, AccountID: account, Email: email})
	events.Emit(ctx, Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: sub})
	events.Emit(ctx, Event{Type: EventDomainDeleted, AccountID: account, Domain: removed})
	require.Empty(t, jobs, "nothing may start before the batch runs")
	require.Empty(t, pusher.requests)
	run()
	require.Len(t, jobs, 1, "the batch runs as one background job")
	jobs[0]()
	var got []string
	for _, req := range pusher.requests {
		require.Equal(t, agentv1.ChangeType_DELETE, req.Type)
		switch {
		case req.GetForwarder() != nil:
			got = append(got, "forwarder")
		case req.GetEmail() != nil:
			got = append(got, "email")
		case req.GetSubdomain() != nil:
			got = append(got, "subdomain")
		case req.GetDomain() != nil:
			got = append(got, "domain")
		}
	}
	require.Equal(t, []string{"forwarder", "email", "subdomain", "domain"}, got)
}

// A subdomain removed with its domain leaves the domain's zone alone: the
// zone goes with the domain, and republishing it would push an update for
// a domain the node is about to drop.
func TestSubdomainDNSSkipsRemovedDomain(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, zones.Create(t.Context(), zone))
	events := NewEventDispatcher()
	RegisterDNSHooks(events, zones, repo.NewDnsRecordRepo(db), repo.NewDomainRepo(db), repo.NewNodeRepo(db), repo.NewAccountRepo(db), NewZoneCreator(db))
	var republished int
	events.On(EventDomainDnsChanged, func(context.Context, Event) { republished++ })
	subs := repo.NewSubdomainRepo(db)
	sub := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "root", Status: models.DomainStatusActive}
	require.NoError(t, subs.Create(t.Context(), sub))
	events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: sub})
	require.Equal(t, 1, republished)

	require.NoError(t, subs.Delete(t.Context(), sub.ID))
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
	events.Emit(t.Context(), Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: sub})
	require.Equal(t, 1, republished, "a removed domain's zone must not be republished")
}

func TestSubdomainDNSIgnoresDeletedIncarnations(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, zones.Create(t.Context(), zone))
	records := repo.NewDnsRecordRepo(db)
	events := NewEventDispatcher()
	RegisterDNSHooks(events, zones, records, repo.NewDomainRepo(db), repo.NewNodeRepo(db), repo.NewAccountRepo(db), NewZoneCreator(db))
	subs := repo.NewSubdomainRepo(db)
	old := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "old", Status: models.DomainStatusActive}
	require.NoError(t, subs.Create(t.Context(), old))
	require.NoError(t, subs.Delete(t.Context(), old.ID))
	live := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", DocumentRoot: "new", Status: models.DomainStatusActive}
	require.NoError(t, NewLimitChecker(db).AddSubdomain(t.Context(), live))
	events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: live})
	events.Emit(t.Context(), Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: old})
	got, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	require.Len(t, got, 1, "a delayed delete must preserve the replacement's DNS")
	require.Equal(t, "blog", got[0].Name)
	require.NoError(t, subs.Delete(t.Context(), live.ID))
	events.Emit(t.Context(), Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: live})
	events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: old})
	got, err = records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	require.Empty(t, got, "a delayed create must not restore deleted DNS")
}

type resourcePushFunc func(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error)

func (f resourcePushFunc) PushWithRetry(ctx context.Context, node uuid.UUID, req *agentv1.ChangeRequest, policy RetryPolicy) (*agentv1.ChangeResult, error) {
	return f(ctx, node, req, policy)
}

func TestResourceEventsHoldLockThroughDelivery(t *testing.T) {
	for _, kind := range []string{"mailbox", "subdomain"} {
		t.Run(kind, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			hooks := &AgentPushHooks{
				accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
				logger: slog.Default(), pushTimeout: 10 * time.Second,
				pusher: resourcePushFunc(func(ctx context.Context, _ uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
					if req.Type != agentv1.ChangeType_DELETE {
						return nil, fmt.Errorf("expected DELETE, got %s", req.Type)
					}
					close(entered)
					select {
					case <-release:
						return &agentv1.ChangeResult{Success: true}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}),
			}
			var event Event
			var recreate func(context.Context) error
			if kind == "mailbox" {
				email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", Status: models.EmailStatusDeleted}
				require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
				event = Event{Type: EventEmailDeleted, AccountID: account, Email: email}
				recreate = func(ctx context.Context) error {
					return NewLimitChecker(db).AddEmailAccount(ctx, &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", Status: models.EmailStatusActive})
				}
			} else {
				sub := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", Status: models.DomainStatusDeleted}
				require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))
				event = Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: sub}
				recreate = func(ctx context.Context) error {
					return NewLimitChecker(db).AddSubdomain(ctx, &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", Status: models.DomainStatusActive})
				}
			}
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx, result := SynchronousAgentPushes(ctx)
			delivered := make(chan error, 1)
			go func() {
				events.Emit(ctx, event)
				delivered <- result()
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("delete did not reach the agent")
			}
			created := make(chan error, 1)
			go func() { created <- recreate(ctx) }()
			require.Eventually(t, func() bool {
				var waiting bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'
					AND query LIKE '%FOR NO KEY UPDATE%')`).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond, "recreation must wait on the account lock")
			select {
			case err := <-created:
				t.Fatalf("recreation completed before delete delivery: %v", err)
			default:
			}
			unblock()
			require.NoError(t, <-delivered)
			require.NoError(t, <-created)
		})
	}
}

func TestResourceEventsReportLockFailure(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	blocker, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, blocker.Rollback()) }()
	_, err = repo.NewAccountRepo(blocker).FindByIDForUpdate(t.Context(), account)
	require.NoError(t, err)
	pusher := &statusPushRecorder{}
	hooks := &AgentPushHooks{accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db), pusher: pusher, logger: slog.Default(), pushTimeout: time.Second}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	ctx, result := SynchronousAgentPushes(ctx)
	events.Emit(ctx, Event{Type: EventEmailCreated, AccountID: account, Email: email})
	require.ErrorIs(t, result(), ErrAgentPush)
	require.Empty(t, pusher.requests)
}

func TestSubdomainDNSDeliveryPrecedesNameReuse(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	zones, records := repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, zones.Create(t.Context(), zone))
	pusher := &statusPushRecorder{}
	var jobs []func()
	// The DNS change push reads every domain reader, so build the hooks the
	// way production does rather than a partial literal.
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pusher, hooks.pushTimeout = pusher, time.Second
	hooks.spawn = func(fn func()) { jobs = append(jobs, fn) }
	events := NewEventDispatcher()
	RegisterDNSHooks(events, zones, records, hooks.domains, repo.NewNodeRepo(db), hooks.accounts, NewZoneCreator(db))
	RegisterAgentPushHooks(events, hooks)
	subs := repo.NewSubdomainRepo(db)
	old := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", Status: models.DomainStatusDeleted}
	require.NoError(t, subs.Create(t.Context(), old))
	events.Emit(t.Context(), Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: old})
	live := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "blog", Status: models.DomainStatusActive}
	require.NoError(t, NewLimitChecker(db).AddSubdomain(t.Context(), live))
	events.Emit(t.Context(), Event{Type: EventSubdomainCreated, AccountID: account, Subdomain: live})
	for i := len(jobs) - 1; i >= 0; i-- {
		jobs[i]()
	}
	var lastDomain *agentv1.Domain
	for _, req := range pusher.requests {
		if req.GetDomain() != nil {
			lastDomain = req.GetDomain()
		}
	}
	require.NotNil(t, lastDomain)
	require.Len(t, lastDomain.DnsRecords, 1, "an old queued DNS deletion must not overwrite the replacement's records")
	require.Equal(t, "blog", lastDomain.DnsRecords[0].Name)
}

func TestResourceEventPanicReleasesAccountLock(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	var held *sql.Tx
	t.Cleanup(func() {
		if held != nil {
			if err := held.Rollback(); !errors.Is(err, sql.ErrTxDone) {
				require.NoError(t, err)
			}
		}
	})
	require.PanicsWithValue(t, "broken hook", func() {
		err := repo.NewAccountRepo(db).WithResourceLock(t.Context(), account, func(db repo.DBTX) error {
			held = db.(*sql.Tx)
			panic("broken hook")
		})
		require.NoError(t, err)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := NewLimitChecker(db).AddEmailAccount(ctx, &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "after-panic", Status: models.EmailStatusActive})
	require.NoError(t, err, "a recovered event panic must not strand the account lock")
}

func TestResourceEventWorkerRecoversPanics(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	var jobs []func()
	hooks := &AgentPushHooks{
		accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: time.Second,
		spawn: func(fn func()) { jobs = append(jobs, fn) },
		pusher: resourcePushFunc(func(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error) {
			panic("broken pusher")
		}),
	}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	events.Emit(t.Context(), Event{Type: EventEmailCreated, AccountID: account, Email: email})
	require.Len(t, jobs, 1)
	require.NotPanics(t, jobs[0], "the detached worker must preserve the dispatcher's panic recovery")
	ctx, result := SynchronousAgentPushes(t.Context())
	events.Emit(ctx, Event{Type: EventEmailCreated, AccountID: account, Email: email})
	require.ErrorIs(t, result(), ErrAgentPush)
	require.ErrorContains(t, result(), "broken pusher")
}

// A delivery holds a pooled connection and the account row lock for the
// whole agent push, which can last pushTimeout when the node is down.
// Deliveries queued behind it must wait without a connection, or a burst
// for one account (a cPanel import, a script) drains the panel's pool.
func TestResourceEventsWaitWithoutConnections(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	entered, release := make(chan struct{}, 16), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var wg sync.WaitGroup
	hooks := &AgentPushHooks{
		accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: 20 * time.Second,
		spawn: func(fn func()) {
			wg.Add(1)
			go func() { defer wg.Done(); fn() }()
		},
		pusher: resourcePushFunc(func(ctx context.Context, _ uuid.UUID, _ *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return &agentv1.ChangeResult{Success: true}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}),
	}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	const burst = 8
	for i := range burst {
		email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: fmt.Sprintf("gone%d", i), Status: models.EmailStatusDeleted}
		require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
		events.Emit(t.Context(), Event{Type: EventEmailDeleted, AccountID: account, Email: email})
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no delivery reached the agent")
	}
	// Give the queued deliveries time to reach whatever they wait on.
	time.Sleep(300 * time.Millisecond)
	require.LessOrEqual(t, db.Stats().InUse, 1, "only the delivery in flight may hold a connection")
	unblock()
	wg.Wait()
	require.Len(t, entered, burst-1, "every queued delivery still reaches the agent")
}

func TestResourceQueuePreservesDeliveryTimeout(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "queued", Status: models.EmailStatusDeleted}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	delivered := make(chan time.Duration, 1)
	done := make(chan struct{})
	hooks := &AgentPushHooks{
		accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: time.Second,
		spawn: func(fn func()) { go func() { defer close(done); fn() }() },
		pusher: resourcePushFunc(func(ctx context.Context, _ uuid.UUID, _ *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
			deadline, _ := ctx.Deadline()
			delivered <- time.Until(deadline)
			return &agentv1.ChangeResult{Success: true}, nil
		}),
	}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	gate := hooks.resourceTurns
	var releases []func()
	for range maxLockedResourceDeliveries {
		release, err := gate.enter(t.Context(), uuid.New())
		require.NoError(t, err)
		releases = append(releases, release)
	}
	var once sync.Once
	unblock := func() {
		once.Do(func() {
			for _, release := range releases {
				release()
			}
		})
	}
	t.Cleanup(func() {
		unblock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("queued worker did not exit")
		}
	})
	events.Emit(t.Context(), Event{Type: EventEmailDeleted, AccountID: account, Email: email})
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.turns[account] != nil
	}, time.Second, time.Millisecond, "delivery must start waiting before its timeout is tested")
	// Queueing behind unrelated accounts must not spend this delivery's
	// RPC budget or silently discard it before the node is contacted.
	time.Sleep(2 * hooks.pushTimeout)
	unblock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("queued delivery did not finish")
	}
	require.Len(t, delivered, 1, "queued event must still reach the agent")
	require.Greater(t, <-delivered, hooks.pushTimeout/2)
}

func TestSubdomainDNSWaitsWithoutConnections(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	zones, records := repo.NewDnsZoneRepo(db), repo.NewDnsRecordRepo(db)
	require.NoError(t, zones.Create(t.Context(), &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}))
	sub := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "gone", Status: models.DomainStatusDeleted}
	require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), sub))
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "gone", Status: models.EmailStatusDeleted}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	entered, release := make(chan struct{}, 32), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var wg sync.WaitGroup
	t.Cleanup(func() { unblock(); cancel(); wg.Wait() })
	// The DNS change push reads every domain reader, so build the hooks the
	// way production does rather than a partial literal.
	hooks := NewAgentPushHooks(nil, db, nil, slog.Default())
	hooks.pushTimeout = 5 * time.Second
	hooks.pusher = resourcePushFunc(func(ctx context.Context, _ uuid.UUID, _ *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return &agentv1.ChangeResult{Success: true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	events := NewEventDispatcher()
	RegisterDNSHooks(events, zones, records, hooks.domains, repo.NewNodeRepo(db), hooks.accounts, NewZoneCreator(db))
	RegisterAgentPushHooks(events, hooks)
	ctx, result := SynchronousAgentPushes(ctx)
	wg.Go(func() { events.Emit(ctx, Event{Type: EventEmailDeleted, AccountID: account, Email: email}) })
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("mailbox delivery did not reach the agent")
	}
	const burst = 8
	for range burst {
		wg.Go(func() { events.Emit(ctx, Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: sub}) })
	}
	gate := hooks.resourceTurns
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		turn := gate.turns[account]
		return (turn != nil && turn.users == burst+1) || db.Stats().InUse >= burst+1
	}, 5*time.Second, time.Millisecond, "all DNS hooks must reach the queue or database lock")
	require.Equal(t, 1, db.Stats().InUse, "DNS hooks must share the mailbox gate before opening transactions")
	unblock()
	wg.Wait()
	require.NoError(t, result())
	require.Len(t, entered, 2*burst, "each subdomain must deliver both DNS and vhost changes")
}

func TestDelayedDomainRemovalPreservesRecreatedResources(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	old, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	fwd := &models.EmailForwarder{AccountID: account, DomainID: domain, Source: "sales@" + old.Name, Destination: "ops@example.com"}
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), fwd))
	require.NoError(t, repo.NewEmailForwarderRepo(db).Delete(t.Context(), fwd.ID))
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := &AgentPushHooks{pusher: pusher, accounts: repo.NewAccountRepo(db), domains: repo.NewDomainRepo(db),
		logger: slog.Default(), pushTimeout: time.Second, spawn: func(job func()) { jobs = append(jobs, job) }}
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	ctx, run := OrderedAgentPushes(t.Context())
	events.Emit(ctx, Event{Type: EventEmailForwarderDeleted, AccountID: account, Forwarder: fwd})
	events.Emit(ctx, Event{Type: EventDomainDeleted, AccountID: account, Domain: old})
	run()
	live := &models.Domain{AccountID: account, Name: old.Name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
	require.NoError(t, NewLimitChecker(db).AddDomain(t.Context(), live))
	require.NoError(t, NewLimitChecker(db).AddEmailForwarder(t.Context(), &models.EmailForwarder{
		AccountID: account, DomainID: live.ID, Source: fwd.Source, Destination: fwd.Destination,
	}))
	for _, job := range jobs {
		job()
	}
	require.Empty(t, pusher.requests, "queued deletes must not tear down the recreated domain or forwarder")
}

func TestSubdomainDeleteMatchesFullNameAfterReparenting(t *testing.T) {
	for _, kind := range []string{"subdomain", "domain"} {
		t.Run(kind, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			parent, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
			require.NoError(t, err)
			old := &models.Subdomain{AccountID: account, DomainID: domain, Prefix: "www.blog", Status: models.DomainStatusActive}
			require.NoError(t, repo.NewSubdomainRepo(db).Create(t.Context(), old))
			require.NoError(t, repo.NewSubdomainRepo(db).Delete(t.Context(), old.ID))
			require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
			name := "blog." + parent.Name
			if kind == "domain" {
				name = "www." + name
			}
			newParent := &models.Domain{AccountID: account, Name: name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
			require.NoError(t, NewLimitChecker(db).AddDomain(t.Context(), newParent))
			if kind == "subdomain" {
				require.NoError(t, NewLimitChecker(db).AddSubdomain(t.Context(), &models.Subdomain{
					AccountID: account, DomainID: newParent.ID, Prefix: "www", Status: models.DomainStatusActive,
				}))
			}
			current, err := currentResourceEvent(t.Context(), db, Event{Type: EventSubdomainDeleted, AccountID: account, Subdomain: old})
			require.NoError(t, err)
			require.Nil(t, current, "a web hostname is shared across parent rows and resource types")
		})
	}
}
