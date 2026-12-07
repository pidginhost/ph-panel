//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	mailadapter "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/adapter"
	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// A webmail session keeps the mailbox password for up to 30 days. A
// password reset, or a suspension or deletion anywhere on the ownership
// chain, must end it at once: Session/me and Filter/set stop answering
// and the core filter API is never called.
func TestSessionEndsWhenMailboxAccessChanges(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	ctx := context.Background()

	cases := []struct {
		name   string
		change string
	}{
		{"password reset", `UPDATE email_accounts SET password_hash = 'rotated-test-hash' WHERE id = $1`},
		{"mailbox login suspended", `UPDATE email_accounts SET login_suspended = true WHERE id = $1`},
		{"mailbox deleted", `UPDATE email_accounts SET status = 'deleted' WHERE id = $1`},
		{"domain suspended", `UPDATE domains SET status = 'suspended' WHERE id = (SELECT domain_id FROM email_accounts WHERE id = $1)`},
		{"account suspended", `UPDATE accounts SET status = 'suspended' WHERE id = (SELECT account_id FROM email_accounts WHERE id = $1)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			emailID := seedRevocationMailbox(t, pool)
			var authVersion uuid.UUID
			require.NoError(t, pool.QueryRow(ctx, `SELECT webmail_auth_version FROM email_accounts WHERE id=$1`, emailID).Scan(&authVersion))
			repo := domainsession.NewRepo(pool)
			svc := domainsession.NewService(repo, routerTestKeyring(), time.Hour)
			login, err := svc.Login(ctx, domainsession.LoginInput{
				EmailAccountID: emailID,
				AuthVersion:    authVersion,
				OwnerEmail:     "user@example.com",
				IMAPPassword:   "fake-mailbox-password",
				IP:             net.ParseIP("203.0.113.10"),
			})
			if err != nil {
				t.Fatalf("login: %v", err)
			}
			filters := &countingFilterService{}
			router := revocationRouter(svc, filters)

			for i, kind := range callSessionAndFilter(t, router, login) {
				if kind != "" {
					t.Fatalf("before %s: call %d answered %q, want success", tc.name, i, kind)
				}
			}
			if filters.replaced != 1 {
				t.Fatalf("before %s: Filter/set reached core %d times, want 1", tc.name, filters.replaced)
			}

			if _, err := pool.Exec(ctx, tc.change, emailID); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			for i, kind := range callSessionAndFilter(t, router, login) {
				if kind != "urn:phpanel:webmail:problem:unauthenticated" {
					t.Fatalf("after %s: call %d answered %q, want unauthenticated", tc.name, i, kind)
				}
			}
			if filters.replaced != 1 {
				t.Fatalf("after %s: Filter/set reached core again", tc.name)
			}
			live, err := repo.LiveIDs(ctx, []uuid.UUID{login.SessionID})
			if err != nil {
				t.Fatalf("live ids: %v", err)
			}
			if _, ok := live[login.SessionID]; ok {
				t.Fatalf("after %s: sweeper still sees the session as live and keeps its IMAP connection", tc.name)
			}
		})
	}
}

// The lookup happens before IMAP authentication. A revocation while that
// network call is running must also reject the session it would create.
func TestLoginCannotOutliveMailboxRevocation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	for _, tc := range []struct {
		name    string
		changes []string
		revoked bool
	}{
		{"password reset", []string{`UPDATE email_accounts SET password_hash='changed' WHERE id=$1`}, true},
		{"suspend and resume login", []string{
			`UPDATE email_accounts SET login_suspended=true WHERE id=$1`,
			`UPDATE email_accounts SET login_suspended=false WHERE id=$1`,
		}, true},
		{"incoming and outgoing suspended", []string{
			`UPDATE email_accounts SET incoming_suspended=true, outgoing_suspended=true WHERE id=$1`,
		}, false},
		{"quota change", []string{`UPDATE email_accounts SET quota_mb=512 WHERE id=$1`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			emailID := seedRevocationMailbox(t, pool)
			var owner string
			require.NoError(t, pool.QueryRow(ctx, `SELECT e.local_part || '@' || d.name
				FROM email_accounts e JOIN domains d ON d.id=e.domain_id WHERE e.id=$1`, emailID).Scan(&owner))
			repo := domainsession.NewRepo(pool)
			svc := domainsession.NewService(repo, routerTestKeyring(), time.Hour)
			dials := 0
			login := methods.SessionLogin(methods.SessionDeps{
				Sessions:      newSessionServiceAdapter(svc, nil, nil, nil, nil),
				AccountLookup: mailadapter.NewAccountLookup(pool),
				Mailclient: revocationDial(func() {
					dials++
					for _, change := range tc.changes {
						_, err := pool.Exec(ctx, change, emailID)
						require.NoError(t, err)
					}
				}),
				Audit:       revocationAudit{},
				RateLimiter: methods.NewMemoryRateLimiter(),
				IPProvider:  func(context.Context) net.IP { return net.ParseIP("203.0.113.10") },
			})
			raw, err := json.Marshal(methods.SessionLoginIn{Email: owner, Password: "unused-test-password"})
			require.NoError(t, err)
			out, err := login(ctx, raw)
			require.Equal(t, 1, dials)
			var count int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM webmail_session WHERE email_account_id=$1`, emailID).Scan(&count))
			if tc.revoked {
				var problem *wmhttp.Problem
				require.ErrorAs(t, err, &problem)
				require.Equal(t, http.StatusUnauthorized, problem.Status)
				require.Nil(t, out)
				require.Zero(t, count, "a revoked login created a session")
			} else {
				require.NoError(t, err)
				result, ok := out.(methods.SessionLoginOut)
				require.True(t, ok)
				_, err = repo.Get(ctx, uuid.MustParse(result.SessionState))
				require.NoError(t, err)
				require.Equal(t, 1, count)
			}
		})
	}
}

type revocationDial func()

func (f revocationDial) Dial(context.Context, string, string) error {
	f()
	return nil
}

type revocationAudit struct{}

func (revocationAudit) Record(context.Context, methods.AuditEvent) error { return nil }

type countingFilterService struct{ replaced int }

func (*countingFilterService) List(context.Context, uuid.UUID) ([]methods.MailFilter, error) {
	return nil, nil
}

func (f *countingFilterService) Replace(_ context.Context, _ uuid.UUID, in []methods.MailFilter) ([]methods.MailFilter, error) {
	f.replaced++
	return in, nil
}

type emptySessionLists struct{}

func (emptySessionLists) ListIdentities(context.Context, uuid.UUID) ([]any, error) { return nil, nil }
func (emptySessionLists) ListPrefs(context.Context, uuid.UUID) (map[string]any, error) {
	return nil, nil
}
func (emptySessionLists) ListSpecialFolders(context.Context) (map[string]any, error) {
	return nil, nil
}

func revocationRouter(svc *domainsession.Service, filters methods.FilterService) http.Handler {
	dispatcher := wmhttp.NewDispatcher()
	dispatcher.Register("Session/me", methods.SessionMe(methods.SessionDeps{
		IdentityLister: emptySessionLists{},
		PrefLister:     emptySessionLists{},
		FolderLister:   emptySessionLists{},
	}))
	dispatcher.Register("Filter/set", methods.FilterSet(filters))
	return wmhttp.NewRouter(wmhttp.RouterDeps{
		Dispatcher:   dispatcher,
		SessionMW:    rejectSessionMiddleware,
		RPCSessionMW: wmhttp.OptionalSessionMiddleware(svc),
		CSRFMW:       wmhttp.CSRFMiddleware(),
	})
}

// callSessionAndFilter sends one batch with Session/me and Filter/set and
// returns each call's problem type, or "" for a successful call.
func callSessionAndFilter(t *testing.T, router http.Handler, login domainsession.LoginOutput) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [
			["Session/me", {}, "0"],
			["Filter/set", {"filters": []}, "1"]
		]
	}`))
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieSession, Value: login.SessionID.String()})
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieCSRF, Value: login.CSRFToken})
	req.Header.Set(wmhttp.HeaderCSRF, login.CSRFToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rpc status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := decodeMethodResponses(t, rec.Body.Bytes())
	if len(calls) != 2 {
		t.Fatalf("got %d responses, want 2: %s", len(calls), rec.Body.String())
	}
	kinds := make([]string, len(calls))
	for i, call := range calls {
		var args struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(call[1], &args); err != nil {
			t.Fatalf("decode call %d: %v", i, err)
		}
		kinds[i] = args.Type
	}
	return kinds
}

// The fixture includes every parent required by a live session.
func seedRevocationMailbox(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	userID, accountID, domainID, emailID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	suffix := userID.String()[:8]
	steps := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, email, username, password_hash, role) VALUES ($1, $2, $3, 'x', 'account')`,
			[]any{userID, "revoke-" + suffix + "@example.com", "revoke-" + suffix}},
		{`INSERT INTO accounts (id, user_id, reseller_id) VALUES ($1, $2, $2)`, []any{accountID, userID}},
		{`INSERT INTO domains (id, account_id, name) VALUES ($1, $2, $3)`,
			[]any{domainID, accountID, "revoke-" + suffix + ".example.com"}},
		{`INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash) VALUES ($1, $2, $3, 'user', 'x')`,
			[]any{emailID, accountID, domainID}},
	}
	for _, step := range steps {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM webmail_session WHERE email_account_id = $1`, emailID)
		_, _ = pool.Exec(ctx, `DELETE FROM email_accounts WHERE id = $1`, emailID)
		_, _ = pool.Exec(ctx, `DELETE FROM domains WHERE id = $1`, domainID)
		_, _ = pool.Exec(ctx, `DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})
	return emailID
}
