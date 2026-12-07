package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

const routerTestEncKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"

func routerTestKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(routerTestEncKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

func TestRouterRPCAllowsUnauthenticatedSessionLogin(t *testing.T) {
	router := newRPCReachabilityRouter(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Session/login", {"email":"alice@example.com","password":"secret"}, "0"]]
	}`))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := decodeMethodResponses(t, rec.Body.Bytes())
	if got := methodName(t, calls[0]); got != "Session/login" {
		t.Fatalf("method=%q", got)
	}
	if got := findCookie(rec.Result().Cookies(), wmhttp.CookieSession); got == "" {
		t.Fatalf("Session/login did not emit %s", wmhttp.CookieSession)
	}
}

func TestRouterRPCUnauthenticatedEmailQueryReturnsMethodProblem(t *testing.T) {
	router := newRPCReachabilityRouter(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Email/query", {}, "0"]]
	}`))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("want method-level problem over HTTP 200, got status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := decodeMethodResponses(t, rec.Body.Bytes())
	problem := methodProblem(t, calls[0])
	if problem.Type != "urn:phpanel:webmail:problem:unauthenticated" || problem.Status != http.StatusUnauthorized {
		t.Fatalf("problem=%+v", problem)
	}
}

func TestRouterRPCRequiresCSRFWhenSessionCookiePresent(t *testing.T) {
	router := newRPCReachabilityRouter(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Session/login", {"email":"alice@example.com","password":"secret"}, "0"]]
	}`))
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieSession, Value: uuid.NewString()})
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var problem wmhttp.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Type != "urn:phpanel:webmail:problem:csrf" {
		t.Fatalf("problem=%+v", problem)
	}
}

func TestRouterRPCAllowsSameOriginPost(t *testing.T) {
	router := newRPCReachabilityRouter(nil)
	req := httptest.NewRequest(http.MethodPost, "https://webmail.example/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Session/login", {"email":"alice@example.com","password":"secret"}, "0"]]
	}`))
	req.Header.Set("Origin", "https://webmail.example")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRouterRPCRejectsForeignOrigin(t *testing.T) {
	router := newRPCReachabilityRouter(nil)
	req := httptest.NewRequest(http.MethodPost, "https://webmail.example/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Session/login", {"email":"alice@example.com","password":"secret"}, "0"]]
	}`))
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRouterRPCValidSessionCookieStampsContext(t *testing.T) {
	store := newRouterSessionStore()
	sess := domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "alice@example.com",
		CSRFToken:      "csrf-token",
		IP:             net.ParseIP("203.0.113.10"),
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}
	store.rows[sess.ID] = sess

	dispatcher := wmhttp.NewDispatcher()
	dispatcher.Register("Probe/session", func(ctx context.Context, _ json.RawMessage) (any, error) {
		got, ok := wmhttp.SessionFromContext(ctx)
		if !ok {
			return nil, &wmhttp.Problem{
				Type:   "urn:phpanel:webmail:problem:unauthenticated",
				Title:  "unauthenticated",
				Status: http.StatusUnauthorized,
			}
		}
		return map[string]string{"id": got.ID.String()}, nil
	})
	router := wmhttp.NewRouter(wmhttp.RouterDeps{
		Dispatcher:   dispatcher,
		SessionMW:    rejectSessionMiddleware,
		RPCSessionMW: wmhttp.OptionalSessionMiddleware(domainsession.NewService(store, routerTestKeyring(), time.Hour)),
		CSRFMW:       wmhttp.CSRFMiddleware(),
	})

	req := httptest.NewRequest(http.MethodPost, "/api/rpc", strings.NewReader(`{
		"using": [],
		"method_calls": [["Probe/session", {}, "0"]]
	}`))
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieSession, Value: sess.ID.String()})
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieCSRF, Value: sess.CSRFToken})
	req.Header.Set(wmhttp.HeaderCSRF, sess.CSRFToken)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := decodeMethodResponses(t, rec.Body.Bytes())
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(calls[0][1], &out); err != nil {
		t.Fatal(err)
	}
	if out.ID != sess.ID.String() {
		t.Fatalf("session id=%q want %q", out.ID, sess.ID)
	}
}

func TestSessionServiceAdapterAttachesDialedMailclient(t *testing.T) {
	store := newLoginSessionStore()
	svc := domainsession.NewService(store, routerTestKeyring(), time.Hour)
	pool := wmhttp.NewMailclientPool()
	handoff := newMailclientHandoff()
	adapter := newSessionServiceAdapter(svc, pool, handoff, nil, context.Background())

	ctx := methods.ContextWithLoginAttempt(context.Background())
	mc := &mailclient.MailClient{}
	if err := handoff.Put(ctx, mc); err != nil {
		t.Fatal(err)
	}
	out, err := adapter.Login(ctx, methods.SessionLoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "alice@example.com",
		IMAPPassword:   "secret",
		IP:             net.ParseIP("203.0.113.10"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := pool.Lookup(out.SessionID)
	if !ok || got != mc {
		t.Fatalf("pool lookup: got=%p ok=%v want=%p", got, ok, mc)
	}
	if _, ok := handoff.Take(ctx); ok {
		t.Fatal("handoff entry was not consumed")
	}
}

// TestMailclientHandoffIgnoresClientRequestID: X-Request-Id is client
// controlled, so two logins sharing one must still get their own IMAP
// connection, and a request id alone must not key a handoff.
func TestMailclientHandoffIgnoresClientRequestID(t *testing.T) {
	handoff := newMailclientHandoff()
	shared := context.WithValue(context.Background(), chimiddleware.RequestIDKey, "attacker-chosen")
	ctxA := methods.ContextWithLoginAttempt(shared)
	ctxB := methods.ContextWithLoginAttempt(shared)
	mcA, mcB := &mailclient.MailClient{}, &mailclient.MailClient{}
	if err := handoff.Put(ctxA, mcA); err != nil {
		t.Fatal(err)
	}
	if err := handoff.Put(ctxB, mcB); err != nil {
		t.Fatal(err)
	}
	if got, ok := handoff.Take(ctxB); !ok || got != mcB {
		t.Fatalf("login B took %p ok=%v, want its own %p", got, ok, mcB)
	}
	if got, ok := handoff.Take(ctxA); !ok || got != mcA {
		t.Fatalf("login A took %p ok=%v, want its own %p", got, ok, mcA)
	}
	if err := handoff.Put(shared, &mailclient.MailClient{}); err == nil {
		t.Fatal("a request id without a login attempt must not key a handoff")
	}
	if _, ok := handoff.Take(shared); ok {
		t.Fatal("a request id without a login attempt must not take a handoff")
	}
}

func TestSessionServiceAdapterStartsPushBridgeForDialedMailclient(t *testing.T) {
	store := newLoginSessionStore()
	svc := domainsession.NewService(store, routerTestKeyring(), time.Hour)
	pool := wmhttp.NewMailclientPool()
	handoff := newMailclientHandoff()
	deliveries := make(chan struct {
		accountID uuid.UUID
		mailboxID string
	}, 1)
	bridge := &pushBridge{
		deliverMailboxChanged: func(_ context.Context, accountID uuid.UUID, mailboxID string) {
			deliveries <- struct {
				accountID uuid.UUID
				mailboxID string
			}{accountID: accountID, mailboxID: mailboxID}
		},
	}
	adapter := newSessionServiceAdapter(svc, pool, handoff, bridge, context.Background())

	ctx := methods.ContextWithLoginAttempt(context.Background())
	mc := &mailclient.MailClient{}
	if err := handoff.Put(ctx, mc); err != nil {
		t.Fatal(err)
	}
	accountID := uuid.New()
	if _, err := adapter.Login(ctx, methods.SessionLoginInput{
		EmailAccountID: accountID,
		OwnerEmail:     "alice@example.com",
		IMAPPassword:   "secret",
		IP:             net.ParseIP("203.0.113.10"),
	}); err != nil {
		t.Fatal(err)
	}

	mc.Idle().Publish(mailclient.IdleEvent{Folder: "INBOX"})
	select {
	case got := <-deliveries:
		if got.accountID != accountID {
			t.Fatalf("account id=%v want %v", got.accountID, accountID)
		}
		if want := methods.MailboxSlug("INBOX"); got.mailboxID != want {
			t.Fatalf("mailbox id=%q want %q", got.mailboxID, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("push bridge was not started for dialed mailclient")
	}
}

func newRPCReachabilityRouter(rpcSessionMW func(http.Handler) http.Handler) http.Handler {
	dispatcher := wmhttp.NewDispatcher()
	dispatcher.Register("Session/login", func(context.Context, json.RawMessage) (any, error) {
		return methods.SessionLoginOut{
			SessionState: uuid.NewString(),
			CSRFToken:    "csrf-token",
			ExpiresAt:    time.Now().UTC().Add(time.Hour),
			Email:        "alice@example.com",
			Capabilities: []string{methods.CapabilityCore},
		}, nil
	})
	dispatcher.Register("Email/query", methods.EmailQuery(nil, thread.NewCache(1)))
	return wmhttp.NewRouter(wmhttp.RouterDeps{
		Dispatcher:    dispatcher,
		OriginCheckMW: wmhttp.OriginCheckWithSameOrigin(nil),
		SessionMW:     rejectSessionMiddleware,
		RPCSessionMW:  rpcSessionMW,
		CSRFMW:        wmhttp.CSRFMiddleware(),
	})
}

func rejectSessionMiddleware(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "session middleware should not guard /api/rpc", http.StatusUnauthorized)
	})
}

func decodeMethodResponses(t *testing.T, body []byte) [][3]json.RawMessage {
	t.Helper()
	var envelope struct {
		MethodResponses [][3]json.RawMessage `json:"method_responses"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.MethodResponses) == 0 {
		t.Fatalf("no method responses in %s", body)
	}
	return envelope.MethodResponses
}

func methodName(t *testing.T, call [3]json.RawMessage) string {
	t.Helper()
	var name string
	if err := json.Unmarshal(call[0], &name); err != nil {
		t.Fatal(err)
	}
	return name
}

func methodProblem(t *testing.T, call [3]json.RawMessage) wmhttp.Problem {
	t.Helper()
	var problem wmhttp.Problem
	if err := json.Unmarshal(call[1], &problem); err != nil {
		t.Fatal(err)
	}
	return problem
}

func findCookie(cookies []*http.Cookie, name string) string {
	for _, c := range cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

type routerSessionStore struct {
	rows map[uuid.UUID]domainsession.Session
}

func newRouterSessionStore() *routerSessionStore {
	return &routerSessionStore{rows: map[uuid.UUID]domainsession.Session{}}
}

func (s *routerSessionStore) Create(context.Context, domainsession.CreateInput) (domainsession.Session, error) {
	return domainsession.Session{}, errors.New("not used")
}

func (s *routerSessionStore) Get(_ context.Context, id uuid.UUID) (domainsession.Session, error) {
	row, ok := s.rows[id]
	if !ok {
		return domainsession.Session{}, domainsession.ErrNotFound
	}
	return row, nil
}

func (s *routerSessionStore) Touch(context.Context, uuid.UUID) error  { return nil }
func (s *routerSessionStore) Delete(context.Context, uuid.UUID) error { return nil }
func (s *routerSessionStore) DeleteExpired(context.Context) (int64, error) {
	return 0, nil
}

type loginSessionStore struct {
	rows map[uuid.UUID]domainsession.Session
}

func newLoginSessionStore() *loginSessionStore {
	return &loginSessionStore{rows: map[uuid.UUID]domainsession.Session{}}
}

func (s *loginSessionStore) Create(_ context.Context, in domainsession.CreateInput) (domainsession.Session, error) {
	id := uuid.New()
	row := domainsession.Session{
		ID:              id,
		EmailAccountID:  in.EmailAccountID,
		OwnerEmail:      in.OwnerEmail,
		CSRFToken:       in.CSRFToken,
		IMAPPasswordEnc: in.IMAPPasswordEnc,
		IP:              in.IP,
		UserAgent:       in.UserAgent,
		CreatedAt:       time.Now().UTC(),
		LastSeenAt:      time.Now().UTC(),
		ExpiresAt:       in.ExpiresAt,
	}
	s.rows[id] = row
	return row, nil
}

func (s *loginSessionStore) Get(_ context.Context, id uuid.UUID) (domainsession.Session, error) {
	row, ok := s.rows[id]
	if !ok {
		return domainsession.Session{}, domainsession.ErrNotFound
	}
	return row, nil
}

func (s *loginSessionStore) Touch(context.Context, uuid.UUID) error {
	return nil
}

func (s *loginSessionStore) Delete(_ context.Context, id uuid.UUID) error {
	delete(s.rows, id)
	return nil
}

func (s *loginSessionStore) DeleteExpired(context.Context) (int64, error) {
	return 0, nil
}
