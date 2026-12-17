package service

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestOwnershipDeliveryReloadsBeforePush(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	wiring, requests := repairWiring(t, db, account)
	var jobs []func()
	wiring.Push.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	wiring.Events.Emit(t.Context(), Event{Type: EventDomainOwnershipVerified, AccountID: account, Domain: &models.Domain{ID: domain}})
	require.Len(t, jobs, 1)
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), domain))
	jobs[0]()
	require.Empty(t, requests())
}

func TestOwnershipDeliveryWaitsForForwarders(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	d, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain)
	require.NoError(t, err)
	require.NoError(t, repo.NewEmailForwarderRepo(db).Create(t.Context(), &models.EmailForwarder{
		AccountID: account, DomainID: domain, Source: "info@" + d.Name, Destination: "user@example.org",
	}))
	require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}))
	var order []string
	wiring, _ := repairWiringWithRPC(t, db, account, func(method string, req any) error {
		if method == agentv1.MailService_GetMailDNS_FullMethodName {
			order = append(order, "dns")
		} else if req.(*agentv1.ChangeRequest).GetForwarder() != nil {
			order = append(order, "forwarder")
		} else {
			order = append(order, "domain")
		}
		return nil
	})
	var jobs []func()
	wiring.Push.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	wiring.Events.Emit(t.Context(), Event{Type: EventDomainOwnershipVerified, AccountID: account, Domain: d})
	for i := 0; i < len(jobs); i++ {
		jobs[i]()
	}
	require.Equal(t, []string{"domain", "forwarder", "dns", "domain"}, order)
}

func TestOwnershipDeliveryRepairsMailDNSWithoutMailbox(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	zone := &models.DnsZone{DomainID: domain, Status: "active", AdminEmail: "hostmaster.example.com", Serial: 1}
	require.NoError(t, repo.NewDnsZoneRepo(db).Create(t.Context(), zone))
	queries := 0
	wiring, _ := repairWiringWithRPC(t, db, account, func(method string, _ any) error {
		if method == agentv1.MailService_GetMailDNS_FullMethodName {
			queries++
			if queries == 1 {
				return errors.New("mail DNS unavailable")
			}
		}
		return nil
	})
	wiring.Push.WithSpawn(func(fn func()) { fn() })
	timers := &manualTimers{}
	wiring.Repair.afterFunc = timers.after
	wiring.Events.Emit(t.Context(), Event{Type: EventDomainOwnershipVerified, AccountID: account, Domain: &models.Domain{ID: domain}})
	require.Equal(t, 1, queries)
	require.Len(t, timers.fns, 1)
	timers.fireNext(t)
	require.Equal(t, 2, queries)
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(records, func(r models.DnsRecord) bool { return r.Type == "MX" }))
	require.Empty(t, timers.fns)
}

func TestOwnershipReadFailurePreservesPreviousRoute(t *testing.T) {
	db, account, domain := resourceEventFixture(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	hooks := NewAgentPushHooks(nil, db, nil, nil)
	recorder := &statusPushRecorder{}
	hooks.pusher = recorder
	hooks.domains = repo.NewDomainRepo(tx)
	ctx, result := SynchronousAgentPushes(t.Context())
	hooks.onForwarderUpdated(ctx, Event{
		AccountID:         account,
		Forwarder:         &models.EmailForwarder{DomainID: domain, Source: "info@example.org", Destination: "new@example.com"},
		PreviousForwarder: &models.EmailForwarder{DomainID: domain, Source: "info@example.org", Destination: "old@example.com"},
	})
	require.ErrorIs(t, result(), sql.ErrTxDone)
	require.Empty(t, recorder.requests)
}
