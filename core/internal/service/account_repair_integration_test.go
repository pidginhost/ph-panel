package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func repairWiring(t *testing.T, db *sql.DB, account uuid.UUID) (*EventWiring, func() []*agentv1.ChangeRequest) {
	return repairWiringWithRPC(t, db, account, nil)
}

func repairWiringWithRPC(t *testing.T, db *sql.DB, account uuid.UUID, beforeRPC func(string, any) error) (*EventWiring, func() []*agentv1.ChangeRequest) {
	t.Helper()
	_, err := db.Exec(`UPDATE nodes SET agent_url='agent:50051' WHERE id=(SELECT node_id FROM accounts WHERE id=$1)`, account)
	require.NoError(t, err)
	var mu sync.Mutex
	var requests []*agentv1.ChangeRequest
	pusher := NewApplyChangePusher(db, slog.New(slog.DiscardHandler), nil)
	pusher.WithDialer(func(_ uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				if beforeRPC != nil {
					if err := beforeRPC(method, req); err != nil {
						return err
					}
				}
				switch method {
				case agentv1.ProvisioningService_ApplyChange_FullMethodName:
					mu.Lock()
					requests = append(requests, proto.Clone(req.(*agentv1.ChangeRequest)).(*agentv1.ChangeRequest))
					mu.Unlock()
					reply.(*agentv1.ChangeResult).Success = true
					return nil
				case agentv1.MailService_GetMailDNS_FullMethodName:
					reply.(*agentv1.GetMailDNSResponse).MailIpv4 = "192.0.2.10"
					reply.(*agentv1.GetMailDNSResponse).DkimRecord = &agentv1.DKIMRecord{Present: true, Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=TESTKEY"}
					return nil
				default:
					return errors.New("unexpected repair RPC: " + method)
				}
			})},
		})
	})
	wiring := WireEvents(db, pusher, nil, "https://panel.example.com", slog.New(slog.DiscardHandler))
	return wiring, func() []*agentv1.ChangeRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]*agentv1.ChangeRequest(nil), requests...)
	}
}

func TestAccountRepairDoesNotRunPanelSubscribers(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, zones.Create(t.Context(), zone))
	before, err := zones.FindByDomainID(t.Context(), domain)
	require.NoError(t, err)
	wiring, requests := repairWiring(t, db, account)
	panelEvents := 0
	for _, typ := range []EventType{EventAccountCreated, EventDomainCreated, EventEmailCreated, EventDomainDnsChanged} {
		wiring.Events.On(typ, func(context.Context, Event) { panelEvents++ })
	}
	require.NoError(t, wiring.Repair.push(t.Context(), account))
	got := requests()
	require.Len(t, got, 3, "repair sends one current tenant, domain and mailbox")
	require.NotNil(t, got[0].GetTenant())
	require.NotNil(t, got[1].GetDomain())
	require.NotNil(t, got[2].GetEmail())
	require.Zero(t, panelEvents, "repair must not emit events to customer subscribers")
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	require.Empty(t, records, "mail DNS records removed by the tenant must stay absent")
	after, err := zones.FindByDomainID(t.Context(), domain)
	require.NoError(t, err)
	require.Equal(t, before.Serial, after.Serial, "repair must not bump the zone serial")
}

// A mailbox whose create never completed gets the mail DNS a live create
// publishes; the account's other mail domains stay untouched.
func TestAccountRepairPublishesOwedMailDNS(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	other := uuid.New()
	_, err := db.Exec(`INSERT INTO domains (id, account_id, name, document_root, ownership_verified_at, ownership_verified_via)
		VALUES ($1, $2, $3, '/home/test/public_html', NOW(), 'legacy')`, other, account, other.String()+".example.com")
	require.NoError(t, err)
	zones := repo.NewDnsZoneRepo(db)
	zoneOf := map[uuid.UUID]uuid.UUID{}
	for _, id := range []uuid.UUID{domain, other} {
		require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), &models.EmailAccount{AccountID: account, DomainID: id, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}))
		zone := &models.DnsZone{DomainID: id, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
		require.NoError(t, zones.Create(t.Context(), zone))
		zoneOf[id] = zone.ID
	}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "bob", PasswordHash: "hash", Status: models.EmailStatusActive}))
	owed, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	mailQueries := 0
	wiring, requests := repairWiringWithRPC(t, db, account, func(method string, _ any) error {
		if method == agentv1.MailService_GetMailDNS_FullMethodName {
			mailQueries++
		}
		return nil
	})
	panelEvents := 0
	wiring.Events.On(EventDomainDnsChanged, func(context.Context, Event) { panelEvents++ })
	ctx := context.WithValue(t.Context(), repairMailDNSKey{}, &repairMailDNSDebt{domains: map[string]bool{owed.Name: true}})
	require.NoError(t, wiring.Repair.push(ctx, account))
	require.Zero(t, panelEvents, "owed mail DNS must not notify live panel subscribers")
	require.Equal(t, 1, mailQueries, "a domain's mail DNS completes once even with several mailboxes")
	var zonePushes []string
	for _, req := range requests() {
		if req.Type == agentv1.ChangeType_UPDATE && req.GetDomain() != nil {
			zonePushes = append(zonePushes, req.GetDomain().GetName())
		}
	}
	require.Equal(t, []string{owed.Name}, zonePushes, "only the owed domain's new records reach the node")
	records := repo.NewDnsRecordRepo(db)
	published, err := records.ListByZone(t.Context(), zoneOf[domain])
	require.NoError(t, err)
	var mx bool
	for _, r := range published {
		mx = mx || r.Type == "MX"
	}
	require.True(t, mx, "the owed domain gets its mail records")
	untouched, err := records.ListByZone(t.Context(), zoneOf[other])
	require.NoError(t, err)
	require.Empty(t, untouched, "a domain the repair does not owe keeps its records as they are")
}

func TestAccountRepairPreservesDNSDeletionAfterPartialSuccess(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}))
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), zone))
	d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	wiring, _ := repairWiring(t, db, account)
	push := wiring.Repair.push
	calls := 0
	wiring.Repair.push = func(ctx context.Context, id uuid.UUID) error {
		calls++
		if err := push(ctx, id); err != nil {
			return err
		}
		if calls == 1 {
			return errors.New("later resource failed")
		}
		return nil
	}
	timers := &manualTimers{}
	wiring.Repair.afterFunc = timers.after
	wiring.Repair.Schedule(account, d.Name)
	timers.fireNext(t)
	require.Len(t, timers.fns, 1)
	records := repo.NewDnsRecordRepo(db)
	published, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var mxID uuid.UUID
	for _, record := range published {
		if record.Type == "MX" {
			mxID = record.ID
		}
	}
	require.NotEqual(t, uuid.Nil, mxID, "the first attempt must publish mail DNS before the later failure")
	require.NoError(t, records.Delete(t.Context(), mxID))
	timers.fireNext(t)
	require.Equal(t, 2, calls)
	require.Empty(t, timers.fns)
	current, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	for _, record := range current {
		require.NotEqual(t, "MX", record.Type, "retrying another resource must not recreate completed mail DNS")
	}
}

func TestAccountRepairPreservesDNSDeletionAfterLiveCompletion(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}
	require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), zone))
	d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	wiring, _ := repairWiring(t, db, account)
	wiring.Push.WithSpawn(func(fn func()) { fn() })
	timers := &manualTimers{}
	wiring.Repair.afterFunc = timers.after
	wiring.Repair.Schedule(account, d.Name)
	wiring.Events.Emit(t.Context(), Event{Type: EventEmailCreated, AccountID: account, Email: email})
	records := repo.NewDnsRecordRepo(db)
	published, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var mxID uuid.UUID
	for _, record := range published {
		if record.Type == "MX" {
			mxID = record.ID
		}
	}
	require.NotEqual(t, uuid.Nil, mxID, "live mailbox creation must finish mail DNS before the queued repair")
	require.NoError(t, records.Delete(t.Context(), mxID))
	timers.fireNext(t)
	require.Empty(t, timers.fns)
	current, err := records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	for _, record := range current {
		require.NotEqual(t, "MX", record.Type, "an older repair must not recreate DNS completed by a live create")
	}
}

func TestFailedMailDNSSchedulesOnlyBackgroundRecovery(t *testing.T) {
	for _, mode := range []string{"background", "ordered", "waiting caller", "replay"} {
		t.Run(mode, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", PasswordHash: "hash", Status: models.EmailStatusActive}
			require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
			require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}))
			d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
			require.NoError(t, err)
			mailQueries := 0
			wiring, requests := repairWiringWithRPC(t, db, account, func(method string, _ any) error {
				if method == agentv1.MailService_GetMailDNS_FullMethodName {
					mailQueries++
					return errors.New("mail DNS unavailable")
				}
				return nil
			})
			wiring.Push.WithSpawn(func(fn func()) { fn() })
			timers := &manualTimers{}
			wiring.Repair.afterFunc = timers.after
			ctx := t.Context()
			run := func() {}
			result := func() error { return nil }
			switch mode {
			case "ordered":
				ctx, run = OrderedAgentPushes(ctx)
			case "waiting caller":
				ctx, result = SynchronousAgentPushes(ctx)
			case "replay":
				wiring.Repair.delays = []time.Duration{time.Minute}
				wiring.Repair.Schedule(account, d.Name)
				timers.fireNext(t)
			}
			if mode != "replay" {
				wiring.Events.Emit(ctx, Event{Type: EventEmailCreated, AccountID: account, Email: email})
				run()
			}
			require.Equal(t, 1, mailQueries)
			var mailboxes int
			for _, req := range requests() {
				if req.GetEmail() != nil {
					mailboxes++
				}
			}
			require.Equal(t, 1, mailboxes, "mailbox delivery must succeed before mail DNS fails")
			if mode == "waiting caller" {
				require.Error(t, result())
				require.Empty(t, timers.fns)
				return
			}
			if mode == "replay" {
				require.Empty(t, timers.fns, "replay must not schedule itself after exhausting retries")
				wiring.Repair.Schedule(account)
			}
			require.Len(t, timers.fns, 1)
			var owed bool
			wiring.Repair.push = func(ctx context.Context, _ uuid.UUID) error {
				owed = repairOwesMailDNS(ctx, d.Name)
				return nil
			}
			timers.fireNext(t)
			require.True(t, owed, "a successful mailbox with failed mail DNS still owes its domain")
			require.Empty(t, timers.fns)
		})
	}
}

func TestAccountRepairReloadsAfterWaitingForLiveDelivery(t *testing.T) {
	for _, change := range []string{"deleted account", "suspended account", "unplaced account", "deleted domain", "deleted cron"} {
		t.Run(change, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			cron := &models.CronJob{AccountID: account, Schedule: "@daily", Command: "true", Enabled: true}
			require.NoError(t, repo.NewCronJobRepo(db).Create(t.Context(), cron))
			wiring, requests := repairWiring(t, db, account)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			gate := wiring.Events.resourceTurns
			release, err := gate.enter(ctx, account)
			require.NoError(t, err)
			var once sync.Once
			unblock := func() { once.Do(release) }
			done := make(chan error, 1)
			var wg sync.WaitGroup
			wg.Go(func() { done <- wiring.Repair.push(ctx, account) })
			t.Cleanup(func() {
				unblock()
				cancel()
				wg.Wait()
			})
			require.Eventually(t, func() bool {
				gate.mu.Lock()
				defer gate.mu.Unlock()
				return gate.turns[account] != nil && gate.turns[account].users == 2
			}, 5*time.Second, time.Millisecond, "repair must join the live delivery gate")
			require.Empty(t, requests(), "preflight must not send a stale tenant outside the gate")
			switch change {
			case "deleted account":
				_, err = db.Exec(`UPDATE accounts SET status='deleted' WHERE id=$1`, account)
			case "suspended account":
				_, err = db.Exec(`UPDATE accounts SET status='suspended' WHERE id=$1`, account)
			case "unplaced account":
				_, err = db.Exec(`UPDATE accounts SET node_id=NULL WHERE id=$1`, account)
			case "deleted domain":
				err = repo.NewDomainRepo(db).Delete(ctx, domain)
			case "deleted cron":
				err = repo.NewCronJobRepo(db).Delete(ctx, cron.ID)
			}
			require.NoError(t, err)
			unblock()
			err = <-done
			require.NoError(t, err)
			got := requests()
			if change == "deleted account" || change == "unplaced account" {
				require.Empty(t, got, "removed placements must not be provisioned again")
				return
			}
			require.NotEmpty(t, got)
			require.NotNil(t, got[0].GetTenant())
			require.Empty(t, got[0].GetTenant().CronJobs, "cron jobs must be revalidated separately")
			if change == "suspended account" {
				require.Equal(t, "suspended", got[0].GetTenant().Status)
				require.Len(t, got, 3)
			} else {
				require.Len(t, got, 2)
				if change == "deleted domain" {
					require.NotNil(t, got[1].GetCronJob())
				} else {
					require.NotNil(t, got[1].GetDomain())
				}
			}
		})
	}
}

func TestFailedResourcePushSchedulesRepair(t *testing.T) {
	for _, mode := range []string{"background", "ordered", "waiting caller"} {
		t.Run(mode, func(t *testing.T) {
			db, account, domain := resourceEventFixture(t)
			email := &models.EmailAccount{AccountID: account, DomainID: domain, LocalPart: "alice", Status: models.EmailStatusActive}
			require.NoError(t, repo.NewEmailAccountRepo(db).Create(t.Context(), email))
			d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
			require.NoError(t, err)
			owesMailDNS := false
			repair, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
				owesMailDNS = repairOwesMailDNS(ctx, d.Name)
				return nil
			})
			pusher := &failingPusher{}
			hooks := NewAgentPushHooks(nil, db, nil, slog.New(slog.DiscardHandler))
			hooks.pusher = pusher
			hooks.WithRepair(repair)
			hooks.WithSpawn(func(fn func()) { fn() })
			events := NewEventDispatcher()
			RegisterAgentPushHooks(events, hooks)
			ctx := t.Context()
			run := func() {}
			result := func() error { return nil }
			switch mode {
			case "ordered":
				ctx, run = OrderedAgentPushes(ctx)
			case "waiting caller":
				ctx, result = SynchronousAgentPushes(ctx)
			}
			events.Emit(ctx, Event{Type: EventEmailCreated, AccountID: account, Email: email})
			run()
			require.Equal(t, 1, pusher.calls)
			if mode == "waiting caller" {
				require.Error(t, result())
				require.Empty(t, timers.fns)
			} else {
				require.Len(t, timers.fns, 1, "internal synchronous delivery still needs background recovery")
				timers.fireNext(t)
				require.True(t, owesMailDNS, "the mailbox never reached the node, so its mail DNS never ran")
			}
		})
	}
}
