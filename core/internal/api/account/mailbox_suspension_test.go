package account_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// suspensionRecorder records each mailbox change a node receives as
// "TYPE address login=… incoming=… outgoing=…".
type suspensionRecorder struct {
	agentv1.UnimplementedProvisioningServiceServer
	mu      sync.Mutex
	changes []string
}

func (s *suspensionRecorder) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if e := req.GetEmail(); e != nil {
		s.mu.Lock()
		s.changes = append(s.changes, fmt.Sprintf("%s %s login=%t incoming=%t outgoing=%t",
			req.Type, e.GetAddress(), e.GetLoginSuspended(), e.GetIncomingSuspended(), e.GetOutgoingSuspended()))
		s.mu.Unlock()
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

type mailboxBody struct {
	Data models.EmailAccount `json:"data"`
}

func TestSuspendMailboxPushesTheFlags(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	a.events.take()

	node := &suspensionRecorder{}
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, node) }))
	hooks := service.NewAgentPushHooks(pusher, a.db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	service.RegisterAgentPushHooks(a.dispatcher, hooks)

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/suspension",
		`{"login":true,"incoming":false,"outgoing":true}`)
	requireStatus(t, rec, http.StatusOK)
	var got mailboxBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, models.MailboxSuspension{Login: true, Outgoing: true}, got.Data.Suspension())
	require.Equal(t, models.EmailStatusActive, got.Data.Status)

	events := a.events.take()
	require.Len(t, events, 1)
	require.Equal(t, service.EventEmailUpdated, events[0].Type)
	require.Equal(t, models.MailboxSuspension{Login: true, Outgoing: true}, events[0].Email.Suspension())

	for _, job := range jobs {
		job()
	}
	require.Equal(t, []string{"UPDATE info@" + a.domainName + " login=true incoming=false outgoing=true"}, node.changes)

	var login, incoming, outgoing bool
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT login_suspended, incoming_suspended, outgoing_suspended FROM email_accounts WHERE id=$1`, id).
		Scan(&login, &incoming, &outgoing))
	require.Equal(t, []bool{true, false, true}, []bool{login, incoming, outgoing})

	var field, flags string
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT details->>'field', details->>'suspended' FROM audit_logs
		 WHERE resource_id=$1 AND resource_type='email_account' AND action='update'
		 ORDER BY created_at DESC LIMIT 1`, id).Scan(&field, &flags))
	require.Equal(t, "suspension", field)
	require.Equal(t, "login,outgoing", flags)

	// Clearing every flag is pushed as cleared.
	jobs = nil
	node.changes = nil
	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/suspension",
		`{"login":false,"incoming":false,"outgoing":false}`), http.StatusOK)
	for _, job := range jobs {
		job()
	}
	require.Equal(t, []string{"UPDATE info@" + a.domainName + " login=false incoming=false outgoing=false"}, node.changes)
}

func TestSuspendMailboxRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	deleted := createMailbox(t, a, "gone", 300)
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-accounts/"+deleted, ""), http.StatusOK)
	a.events.take()

	for _, tc := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"missing flag", "/email-accounts/" + id + "/suspension", `{"login":true,"incoming":false}`, 422, "invalid_suspension"},
		{"null flag", "/email-accounts/" + id + "/suspension", `{"login":true,"incoming":null,"outgoing":false}`, 422, "invalid_suspension"},
		{"not a bool", "/email-accounts/" + id + "/suspension", `{"login":"yes","incoming":false,"outgoing":false}`, 400, "invalid_request_body"},
		{"bad body", "/email-accounts/" + id + "/suspension", `nope`, 400, "invalid_request_body"},
		{"deleted mailbox", "/email-accounts/" + deleted + "/suspension", `{"login":true,"incoming":true,"outgoing":true}`, 404, "email_account_not_found"},
		{"unknown mailbox", "/email-accounts/" + uuid.NewString() + "/suspension", `{"login":true,"incoming":true,"outgoing":true}`, 404, "email_account_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, a.router, a.token, "PATCH", tc.path, tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
		})
	}

	require.Empty(t, a.events.take())
	var login, incoming, outgoing bool
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT login_suspended, incoming_suspended, outgoing_suspended FROM email_accounts WHERE id=$1`, id).
		Scan(&login, &incoming, &outgoing))
	require.False(t, login || incoming || outgoing)
}

func TestSuspendMailboxUnchangedTouchesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/suspension",
		`{"login":false,"incoming":true,"outgoing":false}`), http.StatusOK)
	a.events.take()

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/suspension",
		`{"login":false,"incoming":true,"outgoing":false}`)
	requireStatus(t, rec, http.StatusOK)
	var got mailboxBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, models.MailboxSuspension{Incoming: true}, got.Data.Suspension())
	require.Empty(t, a.events.take(), "unchanged flags must not touch the node")
}

func TestSuspendMailboxOfAnotherAccountIsNotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	otherDomainID, _ := createOtherAccount(t, a.db)
	var foreign string
	require.NoError(t, a.db.QueryRowContext(t.Context(), `
		INSERT INTO email_accounts (account_id, domain_id, local_part, password_hash, quota_mb, status)
		SELECT account_id, id, 'foreign', 'x', 100, 'active' FROM domains WHERE id=$1
		RETURNING id`, otherDomainID).Scan(&foreign))

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+foreign+"/suspension",
		`{"login":true,"incoming":true,"outgoing":true}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	var login bool
	require.NoError(t, a.db.QueryRowContext(t.Context(), `SELECT login_suspended FROM email_accounts WHERE id=$1`, foreign).Scan(&login))
	require.False(t, login)
}

// A mailbox's CREATE carries its flags, so a replayed create cannot restore
// service the tenant withdrew.
func TestMailboxCreatePushCarriesSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/suspension",
		`{"login":false,"incoming":true,"outgoing":false}`), http.StatusOK)
	a.events.take()

	node := &suspensionRecorder{}
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, node) }))
	hooks := service.NewAgentPushHooks(pusher, a.db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	service.RegisterAgentPushHooks(a.dispatcher, hooks)
	email, err := repo.NewEmailAccountRepo(a.db).FindByID(t.Context(), uuid.MustParse(id))
	require.NoError(t, err)

	a.dispatcher.Emit(t.Context(), service.Event{Type: service.EventEmailCreated, AccountID: email.AccountID, Email: email})
	for _, job := range jobs {
		job()
	}
	require.Contains(t, node.changes, "CREATE info@"+a.domainName+" login=false incoming=true outgoing=false")
}
