package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// mailEventLog records the mail and domain events a request emits. The
// agent push hooks subscribe to the same events, so an event recorded here
// is a change that would reach the node.
type mailEventLog struct {
	mu     sync.Mutex
	events []service.Event
}

func newMailEventLog(d *service.EventDispatcher) *mailEventLog {
	l := &mailEventLog{}
	for _, typ := range []service.EventType{
		service.EventEmailCreated,
		service.EventEmailUpdated,
		service.EventEmailForwarderCreated,
		service.EventEmailForwarderUpdated,
		service.EventEmailForwarderDeleted,
		service.EventDomainDeleted,
	} {
		d.On(typ, func(_ context.Context, e service.Event) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.events = append(l.events, e)
		})
	}
	return l
}

func (l *mailEventLog) take() []service.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.events
	l.events = nil
	return out
}

type mailTestAccount struct {
	router     *chi.Mux
	db         *sql.DB
	token      string
	accountID  uuid.UUID
	domainID   string
	domainName string
	events     *mailEventLog
	dispatcher *service.EventDispatcher
}

func setupMailTestAccount(t *testing.T) *mailTestAccount {
	t.Helper()
	d := service.NewEventDispatcher()
	events := newMailEventLog(d)
	router, db, userID, accountID := setupAccountRouterWithEvents(t, d)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	a := &mailTestAccount{
		router:     router,
		db:         db,
		token:      accountToken(t, userID),
		accountID:  accountID,
		events:     events,
		dispatcher: d,
	}
	a.domainID, a.domainName = mainDomainOf(t, db, accountID)
	// Mail works only on a domain whose ownership is verified.
	if _, err := db.Exec(`UPDATE domains SET ownership_verified_at = NOW(), ownership_verified_via = 'owner' WHERE id = $1`, a.domainID); err != nil {
		t.Fatalf("verify main domain: %v", err)
	}
	return a
}

func mainDomainOf(t *testing.T, db *sql.DB, accountID uuid.UUID) (string, string) {
	t.Helper()
	var id, name string
	if err := db.QueryRowContext(t.Context(),
		`SELECT id, name FROM domains WHERE account_id=$1 AND status!='deleted' ORDER BY created_at LIMIT 1`, accountID,
	).Scan(&id, &name); err != nil {
		t.Fatalf("load main domain: %v", err)
	}
	return id, name
}

// createOtherAccount creates a second tenant under the same reseller and
// returns its main domain.
func createOtherAccount(t *testing.T, db *sql.DB) (domainID, domainName string) {
	t.Helper()
	owner, err := repo.NewUserRepo(db).FindByUsername(t.Context(), "test-acc-owner")
	if err != nil || owner == nil {
		t.Fatalf("load reseller: %v", err)
	}
	seedEligibleNode(t, db)
	suffix := uuid.New().String()[:8]
	acct, _, err := service.NewAccountService(db, nil, nil).CreateAccount(t.Context(), service.CreateAccountInput{
		Username:   "victim-" + suffix,
		Email:      "victim-" + suffix + "@test.local",
		Password:   "testpass",
		ResellerID: owner.ID,
		MainDomain: "victim-" + suffix + ".test",
	})
	if err != nil {
		t.Fatalf("create other account: %v", err)
	}
	return mainDomainOf(t, db, acct.ID)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(b)
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	return resp.Error
}

func countForwarders(t *testing.T, db *sql.DB, accountID uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM email_forwarders WHERE account_id=$1`, accountID).Scan(&n); err != nil {
		t.Fatalf("count forwarders: %v", err)
	}
	return n
}

func countMailboxes(t *testing.T, db *sql.DB, accountID uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM email_accounts WHERE account_id=$1`, accountID).Scan(&n); err != nil {
		t.Fatalf("count mailboxes: %v", err)
	}
	return n
}

// A forwarder row reaches a Postfix map every tenant's mail is looked up
// in. A source on another tenant's domain, or a field that carries a line
// break or whitespace, must be refused before anything is stored or pushed.
func TestCreateEmailForwarderRejectsUnsafeInputWithoutAgentEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	_, victim := createOtherAccount(t, a.db)

	for _, tc := range []struct {
		name    string
		body    map[string]any
		errCode string
	}{
		{"foreign address", map[string]any{"source": "ceo@" + victim, "destination": "x@evil.example"}, "forwarder_source_domain_mismatch"},
		{"foreign catch-all", map[string]any{"source": "@" + victim, "destination": "x@evil.example"}, "forwarder_source_domain_mismatch"},
		{"foreign wildcard catch-all", map[string]any{"source": "*@" + victim, "destination": "x@evil.example"}, "forwarder_source_domain_mismatch"},
		{"crlf smuggling a foreign row", map[string]any{"source": "ceo@" + victim + " x@evil.example\r\nsales@" + a.domainName, "destination": "x@evil.example"}, "invalid_forwarder_source"},
		{"tab smuggling a foreign row", map[string]any{"source": "ceo@" + victim + "\tx@" + a.domainName, "destination": "x@evil.example"}, "invalid_forwarder_source"},
		{"space in source", map[string]any{"source": "sa les", "destination": "x@evil.example"}, "invalid_forwarder_source"},
		{"quote in source", map[string]any{"source": `sa"les`, "destination": "x@evil.example"}, "invalid_forwarder_source"},
		{"crlf in destination", map[string]any{"source": "sales", "destination": "x@evil.example\r\nceo@" + victim + " x@evil.example"}, "invalid_forwarder_destination"},
		{"space in destination", map[string]any{"source": "sales", "destination": "x@evil.example ceo@" + victim}, "invalid_forwarder_destination"},
		{"comma list in destination", map[string]any{"source": "sales", "destination": "x@evil.example,ceo@" + victim}, "invalid_forwarder_destination"},
		{"single-label destination", map[string]any{"source": "sales", "destination": "root@localhost"}, "invalid_forwarder_destination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders", mustJSON(t, tc.body))
			if rec.Code != 422 {
				t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
			}
			if got := errorCode(t, rec); got != tc.errCode {
				t.Fatalf("error = %q, want %q", got, tc.errCode)
			}
			if n := countForwarders(t, a.db, a.accountID); n != 0 {
				t.Fatalf("forwarder rows = %d, want 0", n)
			}
			if got := a.events.take(); len(got) != 0 {
				t.Fatalf("rejected forwarder emitted %d agent event(s): %+v", len(got), got)
			}
		})
	}
}

func TestCreateEmailForwarderStoresCanonicalSourceAndPushesIt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)

	rec := doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": " Sales@" + strings.ToUpper(a.domainName) + " ", "destination": " Ops@Elsewhere.Example "}))
	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	got := a.events.take()
	if len(got) != 1 || got[0].Type != service.EventEmailForwarderCreated || got[0].Forwarder == nil {
		t.Fatalf("expected one forwarder created event, got %+v", got)
	}
	if want := "sales@" + a.domainName; got[0].Forwarder.Source != want {
		t.Fatalf("pushed source = %q, want %q", got[0].Forwarder.Source, want)
	}
	if got[0].Forwarder.Destination != "Ops@Elsewhere.Example" {
		t.Fatalf("pushed destination = %q, want the trimmed destination with its case", got[0].Forwarder.Destination)
	}
}

// Mail routing folds case, so a case variant of another account's domain
// would let this account receive that domain's mail. The variant cannot be
// added at all, so no mailbox, forwarder or agent event can follow from it.
func TestMailOnCaseVariantOfForeignDomainIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	_, victim := createOtherAccount(t, a.db)

	rec := doJSON(t, a.router, a.token, "POST", "/domains", mustJSON(t, map[string]any{"name": strings.ToUpper(victim), "type": "addon"}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("case variant of a foreign domain: expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := countForwarders(t, a.db, a.accountID); n != 0 {
		t.Fatalf("forwarder rows = %d, want 0", n)
	}
	if n := countMailboxes(t, a.db, a.accountID); n != 0 {
		t.Fatalf("mailbox rows = %d, want 0", n)
	}
	if got := a.events.take(); len(got) != 0 {
		t.Fatalf("refused domain emitted %d agent event(s): %+v", len(got), got)
	}
}

func TestMailOwnershipUsesAgentWhitespaceRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	victimID, _ := createOtherAccount(t, a.db)
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !unicode.IsSpace(r) {
			continue
		}
		_, err := a.db.ExecContext(t.Context(), `UPDATE domains SET name=$1 WHERE id=$2`,
			string(r)+strings.ToUpper(a.domainName)+string(r), victimID)
		require.NoError(t, err)
		for _, endpoint := range []string{"email-accounts", "email-forwarders"} {
			body := map[string]any{"local_part": "admin", "password": "mailpass", "source": "admin", "destination": "ops@example.net"}
			rec := doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/"+endpoint, mustJSON(t, body))
			require.Equal(t, 403, rec.Code, "whitespace %U: %s", r, rec.Body.String())
		}
	}
	require.Zero(t, countMailboxes(t, a.db, a.accountID))
	require.Zero(t, countForwarders(t, a.db, a.accountID))
	require.Empty(t, a.events.take())
}

func TestCreateEmailAccountRequiresOwnedDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	victimID, _ := createOtherAccount(t, a.db)

	rec := doJSON(t, a.router, a.token, "POST", "/domains/"+victimID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": "admin", "password": "mailpass"}))
	if rec.Code != 404 {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, a.router, a.token, "POST", "/domains/not-a-uuid/email-accounts",
		mustJSON(t, map[string]any{"local_part": "admin", "password": "mailpass"}))
	if rec.Code != 400 {
		t.Fatalf("expected 400 for a malformed domain id, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := countMailboxes(t, a.db, a.accountID); n != 0 {
		t.Fatalf("mailbox rows = %d, want 0", n)
	}
	if got := a.events.take(); len(got) != 0 {
		t.Fatalf("refused mailbox emitted %d agent event(s): %+v", len(got), got)
	}
}

func TestCreateEmailAccountValidatesLocalPart(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)

	for _, local := range []string{
		`a"b`,
		`x";evil = "y`,
		"o'brien",
		"a b",
		"a\r\nb",
		"a\tb",
		"a,b",
		"a%b",
		"a/b",
		"a@b",
		".a",
		"a..b",
		"café",
		strings.Repeat("a", 65),
	} {
		t.Run(local, func(t *testing.T) {
			rec := doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
				mustJSON(t, map[string]any{"local_part": local, "password": "mailpass"}))
			if rec.Code != 422 {
				t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
			}
			if got := errorCode(t, rec); got != "invalid_local_part" {
				t.Fatalf("error = %q, want invalid_local_part", got)
			}
		})
	}
	if n := countMailboxes(t, a.db, a.accountID); n != 0 {
		t.Fatalf("mailbox rows = %d, want 0", n)
	}
	if got := a.events.take(); len(got) != 0 {
		t.Fatalf("rejected mailboxes emitted %d agent event(s)", len(got))
	}

	rec := doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": " First.Last+news ", "password": "mailpass"}))
	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	got := a.events.take()
	if len(got) != 1 || got[0].Email == nil || got[0].Email.LocalPart != "first.last+news" {
		t.Fatalf("expected one email created event for first.last+news, got %+v", got)
	}
}

// A removed domain's forwarders must go with it: the node refuses a
// forwarder on a domain the tenant no longer holds, and one left behind
// would claim mail for whoever adds the domain next.
func TestRemoveDomainRemovesItsForwarders(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)

	rec := doJSON(t, a.router, a.token, "POST", "/domains",
		mustJSON(t, map[string]any{"name": "addon-" + uuid.New().String()[:8] + ".test", "type": "addon"}))
	addonID := requireCreatedID(t, rec, "addon domain")
	for _, body := range []map[string]any{
		{"source": "sales", "destination": "ops@elsewhere.example"},
		{"catch_all": true, "destination": "ops@elsewhere.example"},
	} {
		requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-forwarders", mustJSON(t, body)), "addon forwarder")
	}
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": "info", "destination": "ops@elsewhere.example"})), "main domain forwarder")
	a.events.take()

	rec = doJSON(t, a.router, a.token, "DELETE", "/domains/"+addonID+"?keep_files=true", "")
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var onAddon, onMain int
	if err := a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM email_forwarders WHERE domain_id=$1`, addonID).Scan(&onAddon); err != nil {
		t.Fatalf("count addon forwarders: %v", err)
	}
	if err := a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM email_forwarders WHERE domain_id=$1`, a.domainID).Scan(&onMain); err != nil {
		t.Fatalf("count main forwarders: %v", err)
	}
	if onAddon != 0 || onMain != 1 {
		t.Fatalf("forwarders after removal: addon=%d main=%d, want 0 and 1", onAddon, onMain)
	}

	got := a.events.take()
	var types []service.EventType
	for _, e := range got {
		types = append(types, e.Type)
	}
	want := []service.EventType{service.EventEmailForwarderDeleted, service.EventEmailForwarderDeleted, service.EventDomainDeleted}
	if len(types) != len(want) {
		t.Fatalf("events = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("events = %v, want %v", types, want)
		}
	}
}

func TestDeleteForwarderFailureKeepsRoutingAndEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	id := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": "sales", "destination": "ops@example.com"})), "forwarder")
	a.events.take()
	name := "fail_forwarder_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := a.db.ExecContext(t.Context(), fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected forwarder delete failure'; END $$;
		CREATE TRIGGER %s BEFORE DELETE ON email_forwarders FOR EACH ROW
		WHEN (OLD.id = '%s') EXECUTE FUNCTION %s()`, name, name, id, name))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := a.db.ExecContext(context.Background(), fmt.Sprintf("DROP TRIGGER %s ON email_forwarders; DROP FUNCTION %s()", name, name))
		require.NoError(t, err)
	})

	rec := doJSON(t, a.router, a.token, "DELETE", "/email-forwarders/"+id, "")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.Equal(t, "forwarder_delete_failed", errorCode(t, rec))
	require.Equal(t, 1, countForwarders(t, a.db, a.accountID))
	require.Empty(t, a.events.take(), "failed deletion must not reach agent or webhook handlers")
	var audits int
	err = a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_logs WHERE resource_id=$1 AND action='delete'`, id).Scan(&audits)
	require.NoError(t, err)
	require.Zero(t, audits)
}

func TestRemoveDomainRollsBackMailCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, fail := range []string{"forwarder", "domain", "commit"} {
		t.Run(fail, func(t *testing.T) {
			a := setupMailTestAccount(t)
			for _, source := range []string{"a", "b"} {
				requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
					mustJSON(t, map[string]any{"source": source, "destination": "ops@elsewhere.example"})), "forwarder")
			}
			a.events.take()

			name := "fail_mail_cleanup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			table, operation, condition := "email_forwarders", "DELETE", fmt.Sprintf("OLD.domain_id = '%s' AND OLD.source = 'b@%s'", a.domainID, a.domainName)
			trigger, timing, deferral := "TRIGGER", "BEFORE", ""
			if fail != "forwarder" {
				table, operation, condition = "domains", "UPDATE", fmt.Sprintf("OLD.id = '%s' AND NEW.status = 'deleted'", a.domainID)
			}
			if fail == "commit" {
				trigger, timing, deferral = "CONSTRAINT TRIGGER", "AFTER", "DEFERRABLE INITIALLY DEFERRED"
			}
			_, err := a.db.ExecContext(t.Context(), fmt.Sprintf(`
				CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'injected cleanup failure'; END $$;
				CREATE %s %s %s %s ON %s %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION %s()`,
				name, trigger, name, timing, operation, table, deferral, condition, name))
			require.NoError(t, err)
			t.Cleanup(func() {
				_, err := a.db.ExecContext(context.Background(), fmt.Sprintf("DROP TRIGGER %s ON %s; DROP FUNCTION %s()", name, table, name))
				require.NoError(t, err)
			})

			rec := doJSON(t, a.router, a.token, "DELETE", "/domains/"+a.domainID+"?keep_files=true", "")
			require.Equal(t, 500, rec.Code, rec.Body.String())
			require.Equal(t, 2, countForwarders(t, a.db, a.accountID), "failed removal must preserve all forwarders")
			domain, err := repo.NewDomainRepo(a.db).FindByID(t.Context(), uuid.MustParse(a.domainID))
			require.NoError(t, err)
			require.NotEqual(t, "deleted", domain.Status)
			require.Empty(t, a.events.take(), "rolled-back changes must not reach the agent")
			var audits int
			err = a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_logs WHERE user_id=(SELECT user_id FROM accounts WHERE id=$1) AND action='delete'`, a.accountID).Scan(&audits)
			require.NoError(t, err)
			require.Zero(t, audits, "rolled-back changes must not be audited as deleted")
		})
	}
}

func TestRemoveDomainPublishesOnlyCommittedCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": "sales", "destination": "ops@elsewhere.example"})), "forwarder")
	a.events.take()
	var statuses []string
	a.dispatcher.On(service.EventEmailForwarderDeleted, func(ctx context.Context, _ service.Event) {
		domain, err := repo.NewDomainRepo(a.db).FindByID(ctx, uuid.MustParse(a.domainID))
		require.NoError(t, err)
		statuses = append(statuses, domain.Status)
	})
	rec := doJSON(t, a.router, a.token, "DELETE", "/domains/"+a.domainID+"?keep_files=true", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Equal(t, []string{"deleted"}, statuses, "subscribers must observe committed domain deletion")
}

type pausedMailBody struct {
	io.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *pausedMailBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return b.Reader.Read(p)
}

func TestCreateForwarderCannotOutliveDomainRemoval(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	body := &pausedMailBody{
		Reader:  strings.NewReader(`{"source":"late","destination":"ops@elsewhere.example"}`),
		started: make(chan struct{}), release: make(chan struct{}),
	}
	var release sync.Once
	resume := func() { release.Do(func() { close(body.release) }) }
	req := httptest.NewRequest("POST", "/domains/"+a.domainID+"/email-forwarders", body).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.router.ServeHTTP(rec, req)
	}()
	defer func() {
		resume()
		cancel()
		<-done
	}()
	select {
	case <-body.started:
	case <-time.After(5 * time.Second):
		t.Fatal("create request did not reach body decoding")
	}
	// The create request has validated ownership but has not inserted yet.
	deleted := doJSON(t, a.router, a.token, "DELETE", "/domains/"+a.domainID+"?keep_files=true", "")
	require.Equal(t, 200, deleted.Code, deleted.Body.String())
	a.events.take()
	resume()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("create request did not finish")
	}
	require.Equal(t, 404, rec.Code, rec.Body.String())
	require.Equal(t, "domain_not_found", errorCode(t, rec))
	require.Zero(t, countForwarders(t, a.db, a.accountID))
	require.Empty(t, a.events.take(), "late create must not push an orphaned alias")
}

func TestDomainRemovalSerializesWithForwarderInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, first := range []string{"insert", "delete"} {
		t.Run(first+"_first", func(t *testing.T) {
			a := setupMailTestAccount(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tx, err := a.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var blocker int
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			method, endpoint, body, wantStatus := "DELETE", "/domains/"+a.domainID+"?keep_files=true", "", 200
			if first == "insert" {
				require.NoError(t, repo.NewEmailForwarderRepo(tx).Create(ctx, &models.EmailForwarder{
					AccountID: a.accountID, DomainID: uuid.MustParse(a.domainID),
					Source: "pending@" + a.domainName, Destination: "ops@elsewhere.example",
				}))
			} else {
				require.NoError(t, repo.NewDomainRepo(tx).Delete(ctx, uuid.MustParse(a.domainID)))
				method, endpoint, body, wantStatus = "POST", "/domains/"+a.domainID+"/email-forwarders",
					`{"source":"pending","destination":"ops@elsewhere.example"}`, 404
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
			require.Zero(t, countForwarders(t, a.db, a.accountID))
			if first == "insert" {
				events := a.events.take()
				require.Len(t, events, 2)
				require.Equal(t, service.EventEmailForwarderDeleted, events[0].Type)
				require.Equal(t, "pending@"+a.domainName, events[0].Forwarder.Source)
				require.Equal(t, service.EventDomainDeleted, events[1].Type)
			} else {
				require.Empty(t, a.events.take())
			}
		})
	}
}

// A removed domain takes its mailboxes and subdomains with it. Left live,
// the node keeps serving them, Push Config replays them, and they still
// count toward the plan.
func TestRemoveDomainRemovesItsMailboxesAndSubdomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	var removed []service.Event
	for _, typ := range []service.EventType{service.EventEmailDeleted, service.EventSubdomainDeleted, service.EventDomainDeleted} {
		a.dispatcher.On(typ, func(_ context.Context, e service.Event) { removed = append(removed, e) })
	}

	addonID := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains",
		mustJSON(t, map[string]any{"name": "addon-" + uuid.New().String()[:8] + ".test", "type": "addon"})), "addon domain")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": "sales", "password": "mailpass"})), "addon mailbox")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "public_html/blog"})), "addon subdomain")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+a.domainID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": "info", "password": "mailpass"})), "main mailbox")

	rec := doJSON(t, a.router, a.token, "DELETE", "/domains/"+addonID+"?keep_files=true", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())

	var liveMail, liveSubs int
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM email_accounts WHERE domain_id=$1 AND status!='deleted'`, addonID).Scan(&liveMail))
	require.NoError(t, a.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM subdomains WHERE domain_id=$1 AND status!='deleted'`, addonID).Scan(&liveSubs))
	require.Zero(t, liveMail, "the removed domain's mailboxes must be deleted")
	require.Zero(t, liveSubs, "the removed domain's subdomains must be deleted")
	mailboxes, err := repo.NewEmailAccountRepo(a.db).CountByAccount(t.Context(), a.accountID)
	require.NoError(t, err)
	require.Equal(t, 1, mailboxes, "only the main domain's mailbox still counts")

	// Children go first: the node refuses mail on a domain it has dropped.
	require.Len(t, removed, 3)
	require.Equal(t, service.EventEmailDeleted, removed[0].Type)
	require.Equal(t, "sales", removed[0].Email.LocalPart)
	require.Equal(t, service.EventSubdomainDeleted, removed[1].Type)
	require.Equal(t, "blog", removed[1].Subdomain.Prefix)
	require.Equal(t, service.EventDomainDeleted, removed[2].Type)
}

// provisioningRecorder records the kind of every change the node receives.
type provisioningRecorder struct {
	agentv1.UnimplementedProvisioningServiceServer
	mu    sync.Mutex
	kinds []string
}

func (s *provisioningRecorder) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	kind := req.Type.String()
	switch {
	case req.GetForwarder() != nil:
		kind += " forwarder"
	case req.GetEmail() != nil:
		kind += " email"
	case req.GetSubdomain() != nil:
		kind += " subdomain"
	case req.GetDomain() != nil:
		kind += " domain"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, kind)
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

// Child cleanup is attempted before domain cleanup. The pushes run in the
// background, so ordering the events alone does not preserve delivery order.
func TestRemoveDomainPushesChildrenBeforeDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	addonID := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains",
		mustJSON(t, map[string]any{"name": "order-" + uuid.New().String()[:8] + ".test", "type": "addon"})), "addon domain")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-forwarders",
		mustJSON(t, map[string]any{"source": "sales", "destination": "ops@elsewhere.example"})), "addon forwarder")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": "info", "password": "mailpass"})), "addon mailbox")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "public_html/blog"})), "addon subdomain")

	node := &provisioningRecorder{}
	pusher := service.NewApplyChangePusher(a.db, nil, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, node) }))
	hooks := service.NewAgentPushHooks(pusher, a.db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(fn func()) { jobs = append(jobs, fn) })
	service.RegisterAgentPushHooks(a.dispatcher, hooks)

	rec := doJSON(t, a.router, a.token, "DELETE", "/domains/"+addonID+"?keep_files=true", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	// Start the background work last-started first.
	for i := len(jobs) - 1; i >= 0; i-- {
		jobs[i]()
	}
	require.Equal(t, []string{"DELETE forwarder", "DELETE email", "DELETE subdomain", "DELETE domain"}, node.kinds)
}

// A mailbox or subdomain insert that races domain removal either commits
// first, and the removal then deletes it, or waits for the removal and is
// refused. Neither order may leave a live child under a removed domain.
func TestDomainRemovalSerializesWithMailboxAndSubdomainInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, kind := range []string{"mailbox", "subdomain"} {
		for _, first := range []string{"insert", "delete"} {
			t.Run(kind+"/"+first+"_first", func(t *testing.T) {
				a := setupMailTestAccount(t)
				domainID := uuid.MustParse(a.domainID)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				tx, err := a.db.BeginTx(ctx, nil)
				require.NoError(t, err)
				defer tx.Rollback() //nolint:errcheck
				var blocker int
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
				method, endpoint, body, wantStatus := "DELETE", "/domains/"+a.domainID+"?keep_files=true", "", 200
				switch {
				case first == "insert" && kind == "mailbox":
					require.NoError(t, repo.NewEmailAccountRepo(tx).Create(ctx, &models.EmailAccount{
						AccountID: a.accountID, DomainID: domainID, LocalPart: "pending",
						PasswordHash: "x", QuotaMB: 100, Status: models.EmailStatusActive,
					}))
				case first == "insert":
					require.NoError(t, repo.NewSubdomainRepo(tx).Create(ctx, &models.Subdomain{
						AccountID: a.accountID, DomainID: domainID, Prefix: "pending",
						DocumentRoot: "public_html/pending", Status: models.DomainStatusActive,
					}))
				case kind == "mailbox":
					require.NoError(t, repo.NewDomainRepo(tx).Delete(ctx, domainID))
					method, endpoint, body, wantStatus = "POST", "/domains/"+a.domainID+"/email-accounts",
						`{"local_part":"pending","password":"mailpass"}`, 404
				default:
					require.NoError(t, repo.NewDomainRepo(tx).Delete(ctx, domainID))
					method, endpoint, body, wantStatus = "POST", "/domains/"+a.domainID+"/subdomains",
						`{"prefix":"pending","document_root":"public_html/pending"}`, 404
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
				if first == "delete" {
					require.Equal(t, "domain_not_found", errorCode(t, rec))
				}
				table := "email_accounts"
				if kind == "subdomain" {
					table = "subdomains"
				}
				var live int
				require.NoError(t, a.db.QueryRowContext(t.Context(),
					`SELECT count(*) FROM `+table+` WHERE domain_id=$1 AND status!='deleted'`, domainID).Scan(&live))
				require.Zero(t, live, "no live child may remain under the removed domain")
			})
		}
	}
}

// Domains removed before removal cascaded can still hold live mailbox and
// subdomain rows. Those must not count toward the plan or show as usage.
func TestUsageIgnoresChildrenOfRemovedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := setupMailTestAccount(t)
	addonID := requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains",
		mustJSON(t, map[string]any{"name": "legacy-" + uuid.New().String()[:8] + ".test", "type": "addon"})), "addon domain")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/email-accounts",
		mustJSON(t, map[string]any{"local_part": "sales", "password": "mailpass"})), "addon mailbox")
	requireCreatedID(t, doJSON(t, a.router, a.token, "POST", "/domains/"+addonID+"/subdomains",
		mustJSON(t, map[string]any{"prefix": "blog", "document_root": "public_html/blog"})), "addon subdomain")
	_, err := a.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, addonID)
	require.NoError(t, err)

	emails := repo.NewEmailAccountRepo(a.db)
	listed, err := emails.ListByAccount(t.Context(), a.accountID)
	require.NoError(t, err)
	require.Empty(t, listed, "a removed domain's mailbox must not be replayed to the node")
	count, err := emails.CountByAccount(t.Context(), a.accountID)
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = repo.NewSubdomainRepo(a.db).CountByAccount(t.Context(), a.accountID)
	require.NoError(t, err)
	require.Zero(t, count)

	rec := doJSON(t, a.router, a.token, "GET", "/usage", "")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			EmailCount     int `json:"email_count"`
			SubdomainCount int `json:"subdomain_count"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	require.Zero(t, resp.Data.EmailCount)
	require.Zero(t, resp.Data.SubdomainCount)
}
