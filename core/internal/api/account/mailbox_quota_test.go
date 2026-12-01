package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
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

// mailboxRecorder records each mailbox change a node receives as
// "TYPE address quota_bytes".
type mailboxRecorder struct {
	agentv1.UnimplementedProvisioningServiceServer
	mu      sync.Mutex
	changes []string
}

func (s *mailboxRecorder) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if e := req.GetEmail(); e != nil {
		s.mu.Lock()
		s.changes = append(s.changes, req.Type.String()+" "+e.GetAddress()+" "+uintString(e.GetQuotaBytes()))
		s.mu.Unlock()
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

func uintString(v uint64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func createMailbox(t *testing.T, a *mailTestAccount, local string, quotaMB int) string {
	t.Helper()
	return requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": local, "password": "mailbox-pass-1", "quota_mb": quotaMB})), "mailbox")
}

func setUsedMB(t *testing.T, a *mailTestAccount, id string, usedMB int) {
	t.Helper()
	_, err := a.db.ExecContext(t.Context(), `UPDATE email_accounts SET used_mb=$2 WHERE id=$1`, id, usedMB)
	require.NoError(t, err)
}

func TestUpdateMailboxQuotaPushesTheNewQuota(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	setUsedMB(t, a, id, 120)
	a.events.take()

	node := &mailboxRecorder{}
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, node) }))
	hooks := service.NewAgentPushHooks(pusher, a.db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	service.RegisterAgentPushHooks(a.dispatcher, hooks)

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/quota", `{"quota_mb":500}`)
	requireStatus(t, rec, http.StatusOK)
	var got struct {
		Data models.EmailAccount `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, 500, got.Data.QuotaMB)

	events := a.events.take()
	require.Len(t, events, 1)
	require.Equal(t, service.EventEmailUpdated, events[0].Type)
	require.Equal(t, 500, events[0].Email.QuotaMB)

	for _, job := range jobs {
		job()
	}
	require.Equal(t, []string{"UPDATE info@" + a.domainName + " 524288000"}, node.changes)

	var stored int
	require.NoError(t, a.db.QueryRowContext(t.Context(), `SELECT quota_mb FROM email_accounts WHERE id=$1`, id).Scan(&stored))
	require.Equal(t, 500, stored)
}

func TestUpdateMailboxQuotaRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	setUsedMB(t, a, id, 200)
	deleted := createMailbox(t, a, "gone", 300)
	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-accounts/"+deleted, ""), http.StatusOK)
	plan := createLimitPlan(t, a.db, func(p *models.Plan) { p.EmailQuotaMB = 1000 })
	assignPlan(t, a.db, a.accountID, plan.ID)
	a.events.take()

	for _, tc := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"below usage", "/email-accounts/" + id + "/quota", `{"quota_mb":150}`, 422, "quota_below_usage"},
		{"zero", "/email-accounts/" + id + "/quota", `{"quota_mb":0}`, 422, "invalid_quota"},
		{"negative", "/email-accounts/" + id + "/quota", `{"quota_mb":-5}`, 422, "invalid_quota"},
		{"bad body", "/email-accounts/" + id + "/quota", `nope`, 400, "invalid_request_body"},
		{"deleted mailbox", "/email-accounts/" + deleted + "/quota", `{"quota_mb":400}`, 404, "email_account_not_found"},
		{"unknown mailbox", "/email-accounts/" + uuid.NewString() + "/quota", `{"quota_mb":400}`, 404, "email_account_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, a.router, a.token, "PATCH", tc.path, tc.body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
		})
	}

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/quota", `{"quota_mb":2000}`)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "exceeds plan limit")

	require.Empty(t, a.events.take())
	var stored int
	require.NoError(t, a.db.QueryRowContext(t.Context(), `SELECT quota_mb FROM email_accounts WHERE id=$1`, id).Scan(&stored))
	require.Equal(t, 300, stored)
}

// The usage check belongs to the write itself: a usage report that lands
// between the handler's read and the update must still refuse a quota
// below it.
func TestUpdateQuotaChecksTheUsageStoredAtWriteTime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 500)
	setUsedMB(t, a, id, 300)
	emails := repo.NewEmailAccountRepo(a.db)

	require.ErrorIs(t, emails.UpdateQuota(t.Context(), uuid.MustParse(id), 200), repo.ErrEmailQuotaBelowUsage)
	require.NoError(t, emails.UpdateQuota(t.Context(), uuid.MustParse(id), 300))

	requireStatus(t, doJSON(t, a.router, a.token, "DELETE", "/email-accounts/"+id, ""), http.StatusOK)
	require.ErrorIs(t, emails.UpdateQuota(t.Context(), uuid.MustParse(id), 400), sql.ErrNoRows)
}

func TestUpdateMailboxQuotaToItsUsageOrCurrentValue(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := createMailbox(t, a, "info", 300)
	setUsedMB(t, a, id, 200)
	a.events.take()

	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/quota", `{"quota_mb":300}`), http.StatusOK)
	require.Empty(t, a.events.take(), "an unchanged quota must not touch the node")

	requireStatus(t, doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+id+"/quota", `{"quota_mb":200}`), http.StatusOK)
	require.Len(t, a.events.take(), 1, "a quota equal to the usage is allowed")
}

func TestUpdateMailboxQuotaOfAnotherAccountIsNotFound(t *testing.T) {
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

	rec := doJSON(t, a.router, a.token, "PATCH", "/email-accounts/"+foreign+"/quota", `{"quota_mb":400}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	var stored int
	require.NoError(t, a.db.QueryRowContext(t.Context(), `SELECT quota_mb FROM email_accounts WHERE id=$1`, foreign).Scan(&stored))
	require.Equal(t, 100, stored)
}
