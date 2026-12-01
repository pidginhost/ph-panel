package account_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// forwarderRecorder records each forwarder change a node receives as
// "TYPE source destination".
type forwarderRecorder struct {
	agentv1.UnimplementedProvisioningServiceServer
	mu      sync.Mutex
	changes []string
	// rejectCreate makes the node refuse forwarder creations.
	rejectCreate bool
}

func (s *forwarderRecorder) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	f := req.GetForwarder()
	if f == nil {
		return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, req.Type.String()+" "+f.GetSource()+" "+f.GetDestination())
	if s.rejectCreate && req.Type == agentv1.ChangeType_CREATE {
		return &agentv1.ChangeResult{Success: false, Message: "postfix map write failed"}, nil
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

// recordForwarderPushes wires agent pushes to a recording node. Pushes are
// collected as jobs so a test decides when, and in which order, they run.
func recordForwarderPushes(t *testing.T, a *mailTestAccount) (*forwarderRecorder, func()) {
	t.Helper()
	node := &forwarderRecorder{}
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, node) }))
	hooks := service.NewAgentPushHooks(pusher, a.db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	service.RegisterAgentPushHooks(a.dispatcher, hooks)
	// Run the last-started job first: the order must not depend on start order.
	return node, func() {
		pending := jobs
		jobs = nil
		for i := len(pending) - 1; i >= 0; i-- {
			pending[i]()
		}
	}
}

func createForwarder(t *testing.T, a *mailTestAccount, source, destination string) string {
	t.Helper()
	return requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": source, "destination": destination})), "forwarder")
}

func TestUpdateEmailForwarderPushesNewPairBeforeRemovingOld(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "old@elsewhere.example")
	a.events.take()
	node, runPushes := recordForwarderPushes(t, a)

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-forwarders/"+id,
		`{"source":"sales","destination":"new@elsewhere.example"}`)
	requireStatus(t, rec, http.StatusOK)
	var got struct {
		Data models.EmailForwarder `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, id, got.Data.ID.String())
	require.Equal(t, "new@elsewhere.example", got.Data.Destination)

	row, err := repo.NewEmailForwarderRepo(a.db).FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)
	require.Equal(t, "new@elsewhere.example", row.Destination)

	events := a.events.take()
	require.Len(t, events, 1)
	require.Equal(t, service.EventEmailForwarderUpdated, events[0].Type)
	require.Equal(t, "new@elsewhere.example", events[0].Forwarder.Destination)
	require.Equal(t, "old@elsewhere.example", events[0].PreviousForwarder.Destination)

	runPushes()
	source := "sales@" + a.domainName
	require.Equal(t, []string{
		"CREATE " + source + " new@elsewhere.example",
		"DELETE " + source + " old@elsewhere.example",
	}, node.changes)
}

// A forwarder deleted before its update reaches the node must still lose
// the pair the update replaced; the deletion only names the new pair.
func TestUpdatedForwarderDeletedBeforeDeliveryLeavesNoRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "old@elsewhere.example")
	node, runPushes := recordForwarderPushes(t, a)

	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-forwarders/"+id,
		`{"source":"sales","destination":"new@elsewhere.example"}`), http.StatusOK)
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-forwarders/"+id, ""), http.StatusOK)
	runPushes()

	source := "sales@" + a.domainName
	require.Equal(t, []string{
		"DELETE " + source + " new@elsewhere.example",
		"DELETE " + source + " old@elsewhere.example",
	}, node.changes)
}

// A node that refuses the new pair keeps the old one: removing it would
// leave the source with no route at all.
func TestForwarderEditKeepsOldRouteWhenNewPairIsRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "old@elsewhere.example")
	node, runPushes := recordForwarderPushes(t, a)
	node.rejectCreate = true

	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-forwarders/"+id,
		`{"source":"sales","destination":"new@elsewhere.example"}`), http.StatusOK)
	runPushes()

	require.Equal(t, []string{"CREATE sales@" + a.domainName + " new@elsewhere.example"}, node.changes)
}

// Two edits racing on one forwarder each name the pair they replaced, so
// the pair in between is removed too instead of staying routed.
func TestConcurrentForwarderEditsNameThePairEachReplaced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "a@elsewhere.example")
	a.events.take()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := a.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	var blocker int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	first := &models.EmailForwarder{
		ID: uuid.MustParse(id), AccountID: a.accountID, DomainID: uuid.MustParse(a.domainID),
		Source: "sales@" + a.domainName, Destination: "b@elsewhere.example",
	}
	replaced, err := repo.NewEmailForwarderRepo(tx).Update(ctx, first)
	require.NoError(t, err)
	require.Equal(t, "a@elsewhere.example", replaced.Destination)

	req := httptest.NewRequest("PATCH", "/email-forwarders/"+id,
		strings.NewReader(`{"source":"sales","destination":"c@elsewhere.example"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.router.ServeHTTP(rec, req)
	}()
	defer func() {
		cancel()
		<-done
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := a.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
		return err == nil && waiting
	}, 5*time.Second, 10*time.Millisecond, "the second edit must wait for the first")
	require.NoError(t, tx.Commit())
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the second edit did not finish after the first committed")
	}
	requireStatus(t, rec, http.StatusOK)

	events := a.events.take()
	require.Len(t, events, 1)
	require.Equal(t, "c@elsewhere.example", events[0].Forwarder.Destination)
	require.Equal(t, "b@elsewhere.example", events[0].PreviousForwarder.Destination)
}

func TestUpdateEmailForwarderCatchAllAndUnchangedValues(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "ops@elsewhere.example")
	a.events.take()

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-forwarders/"+id,
		`{"catch_all":true,"destination":"ops@elsewhere.example"}`)
	requireStatus(t, rec, http.StatusOK)
	require.Contains(t, rec.Body.String(), `"source":"@`+a.domainName+`"`)
	require.Len(t, a.events.take(), 1)

	rec = doJSON(t, a.router, a.token, "PATCH", "/email-forwarders/"+id,
		`{"catch_all":true,"destination":"ops@elsewhere.example"}`)
	requireStatus(t, rec, http.StatusOK)
	require.Empty(t, a.events.take(), "an edit that changes nothing must not touch the node")
}

func TestUpdateEmailForwarderRejectsBadRequestsWithoutEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createForwarder(t, a, "sales", "ops@elsewhere.example")
	createForwarder(t, a, "info", "ops@elsewhere.example")
	otherDomainID, otherDomainName := createOtherAccount(t, a.db)
	foreign := &models.EmailForwarder{
		AccountID: domainAccountID(t, a.db, otherDomainID), DomainID: uuid.MustParse(otherDomainID),
		Source: "foreign@" + otherDomainName, Destination: "x@elsewhere.example",
	}
	require.NoError(t, repo.NewEmailForwarderRepo(a.db).Create(t.Context(), foreign))
	a.events.take()

	for _, tc := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"malformed id", "/email-forwarders/not-a-uuid", `{"source":"sales","destination":"a@b.example"}`, 400, "invalid_forwarder_id"},
		{"unknown id", "/email-forwarders/" + uuid.NewString(), `{"source":"sales","destination":"a@b.example"}`, 404, "forwarder_not_found"},
		{"other account", "/email-forwarders/" + foreign.ID.String(), `{"source":"foreign","destination":"a@b.example"}`, 404, "forwarder_not_found"},
		{"bad body", "/email-forwarders/" + id, `not json`, 400, "invalid_request_body"},
		{"bad destination", "/email-forwarders/" + id, `{"source":"sales","destination":"nope"}`, 422, "invalid_forwarder_destination"},
		{"other domain source", "/email-forwarders/" + id, `{"source":"sales@` + otherDomainName + `","destination":"a@b.example"}`, 422, "forwarder_source_domain_mismatch"},
		{"duplicate pair", "/email-forwarders/" + id, `{"source":"info","destination":"ops@elsewhere.example"}`, 409, "forwarder_already_exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, a.router, a.token, "PATCH", tc.path, tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
		})
	}
	require.Empty(t, a.events.take())
	row, err := repo.NewEmailForwarderRepo(a.db).FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)
	require.Equal(t, "sales@"+a.domainName, row.Source)
	require.Equal(t, "ops@elsewhere.example", row.Destination)
}

// An update that races domain removal either commits first, and the removal
// then deletes the updated pair, or waits for the removal and is refused.
// Either way no route survives under the removed domain.
func TestDomainRemovalSerializesWithForwarderUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, first := range []string{"update", "delete"} {
		t.Run(first+"_first", func(t *testing.T) {
			a := setupMailTestAccount(t)
			id := createForwarder(t, a, "pending", "old@elsewhere.example")
			a.events.take()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tx, err := a.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var blocker int
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			method, endpoint, body, wantStatus := "DELETE", "/domains/"+a.domainID+"?keep_files=true", "", 200
			if first == "update" {
				_, err := repo.NewEmailForwarderRepo(tx).Update(ctx, &models.EmailForwarder{
					ID: uuid.MustParse(id), AccountID: a.accountID, DomainID: uuid.MustParse(a.domainID),
					Source: "pending@" + a.domainName, Destination: "new@elsewhere.example",
				})
				require.NoError(t, err)
			} else {
				require.NoError(t, repo.NewDomainRepo(tx).Delete(ctx, uuid.MustParse(a.domainID)))
				method, endpoint, body, wantStatus = "PATCH", "/email-forwarders/"+id,
					`{"source":"pending","destination":"new@elsewhere.example"}`, 404
			}
			req := httptest.NewRequest(method, endpoint, strings.NewReader(body)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+a.token)
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				a.router.ServeHTTP(rec, req)
			}()
			defer func() {
				cancel()
				<-done
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := a.db.QueryRowContext(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond, "the second operation must wait for the parent's row lock")
			require.NoError(t, tx.Commit())
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("request did not finish after the blocking transaction committed")
			}
			require.Equal(t, wantStatus, rec.Code, rec.Body.String())
			if first == "update" {
				events := a.events.take()
				require.Len(t, events, 2)
				require.Equal(t, service.EventEmailForwarderDeleted, events[0].Type)
				require.Equal(t, "new@elsewhere.example", events[0].Forwarder.Destination)
				require.Equal(t, service.EventDomainDeleted, events[1].Type)
			} else {
				require.Empty(t, a.events.take())
			}
		})
	}
}
