package account_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// This file proves that service.LimitChecker's per-plan resource COUNT
// limits (max_domains, max_subdomains, max_email_accounts,
// max_email_forwarders, max_databases, max_database_users,
// max_parked_domains) are actually enforced end-to-end: a tenant can
// create resources up to the plan's limit (asserted via 201) and is
// blocked with a 403 whose body contains "limit reached" on the next
// attempt. The message-content assertion matters: a bare 403 could also
// be produced by an unrelated validation error, so checking the message
// guards against a false-positive regression test.
//
// setupAccountRouter, accountToken and testSecret are defined in
// account_test.go and reused here rather than redefined.

// shortSuffix returns a short lowercase hex string suitable for building
// unique-but-readable names (domain labels, db names, usernames, ...).
func shortSuffix() string {
	return uuid.New().String()[:8]
}

// doJSON issues an authenticated JSON request against router and returns
// the recorded response.
func doJSON(t *testing.T, router *chi.Mux, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// requireCreatedID asserts a 201 response and returns the "id" field from
// the standard {"data":{"id":...}} envelope used by domains, subdomains,
// email accounts and email forwarders.
func requireCreatedID(t *testing.T, rec *httptest.ResponseRecorder, what string) string {
	t.Helper()
	if rec.Code != 201 {
		t.Fatalf("expected 201 creating %s within limit, got %d: %s", what, rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode %s create response: %v", what, err)
	}
	if resp.Data.ID == "" {
		t.Fatalf("expected %s id in response, got %s", what, rec.Body.String())
	}
	return resp.Data.ID
}

// requireLimitReached asserts a 403 whose error body contains "limit
// reached" (e.g. "domain limit reached (2/2)"). Checking the message, not
// just the status code, is what makes this a real regression guard: a
// stray validation 403 elsewhere would otherwise pass this check for the
// wrong reason.
func requireLimitReached(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if rec.Code != 403 {
		t.Fatalf("expected 403 creating %s over limit, got %d: %s", what, rec.Code, rec.Body.String())
	}
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode %s limit-reached response: %v", what, err)
	}
	if !strings.Contains(resp.Error, "limit reached") {
		t.Fatalf("expected %s error to contain %q, got %q", what, "limit reached", resp.Error)
	}
}

// createLimitPlan inserts a plan whose count limits are all 0 (unlimited)
// except whatever configure sets, and registers cleanup to delete the
// plan row. The row is deleted last among the resources this file
// creates (see assignPlan), since accounts.plan_id has no ON DELETE
// action and would otherwise block the DELETE while still referenced.
func createLimitPlan(t *testing.T, db *sql.DB, configure func(p *models.Plan)) *models.Plan {
	t.Helper()
	p := &models.Plan{Name: "limits-test-" + shortSuffix()}
	if configure != nil {
		configure(p)
	}
	if err := repo.NewPlanRepo(db).Create(t.Context(), p); err != nil {
		t.Fatalf("create limit-test plan: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM plans WHERE id=$1`, p.ID) //nolint:errcheck
	})
	return p
}

// assignPlan points the test account at plan and registers cleanup that
// detaches it again (runs before createLimitPlan's DELETE, since it is
// registered after and t.Cleanup runs last-added-first).
func assignPlan(t *testing.T, db *sql.DB, accountID, planID uuid.UUID) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `UPDATE accounts SET plan_id=$1 WHERE id=$2`, planID, accountID); err != nil {
		t.Fatalf("assign plan to account: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, accountID) //nolint:errcheck
	})
}

// mainDomainID looks up the id of the account's pre-existing main domain
// (created by setupAccountRouter as the account's MainDomain, with type
// "addon" — see service.CreateAccount), used as the parent for
// subdomains, email accounts and email forwarders. setupAccountRouter
// creates exactly one domain per account, so the oldest (only) row is
// unambiguous.
func mainDomainID(t *testing.T, db *sql.DB, accountID uuid.UUID) string {
	t.Helper()
	var id string
	if err := db.QueryRowContext(t.Context(),
		`SELECT id FROM domains WHERE account_id=$1 ORDER BY created_at LIMIT 1`, accountID,
	).Scan(&id); err != nil {
		t.Fatalf("find account main domain: %v", err)
	}
	return id
}

// --- domain ---

func addonDomainBody() string {
	body, _ := json.Marshal(map[string]string{
		"name": "limit-" + shortSuffix() + ".example.com",
		"type": "addon",
	})
	return string(body)
}

func createAddonDomain(t *testing.T, router *chi.Mux, token string) string {
	t.Helper()
	return requireCreatedID(t, doJSON(t, router, token, "POST", "/domains", addonDomainBody()), "domain")
}

// --- parked domain ---

func parkedDomainBody(aliasTargetDomainID string) string {
	body, _ := json.Marshal(map[string]string{
		"name":                   "limit-parked-" + shortSuffix() + ".example.com",
		"type":                   "parked",
		"alias_target_domain_id": aliasTargetDomainID,
	})
	return string(body)
}

func createParkedDomain(t *testing.T, router *chi.Mux, token, aliasTargetDomainID string) string {
	t.Helper()
	return requireCreatedID(t, doJSON(t, router, token, "POST", "/domains", parkedDomainBody(aliasTargetDomainID)), "parked domain")
}

// --- subdomain ---

func subdomainBody(prefix string) string {
	return fmt.Sprintf(`{"prefix":%q,"document_root":"public_html/%s"}`, prefix, prefix)
}

func createSubdomain(t *testing.T, router *chi.Mux, token, domainID, prefix string) string {
	t.Helper()
	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/subdomains", subdomainBody(prefix))
	return requireCreatedID(t, rec, "subdomain")
}

// --- email account ---

func emailAccountBody(localPart string) string {
	return fmt.Sprintf(`{"local_part":%q,"password":"limittestpass1","quota_mb":50}`, localPart)
}

func createEmailAccount(t *testing.T, router *chi.Mux, token, domainID, localPart string) string {
	t.Helper()
	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/email-accounts", emailAccountBody(localPart))
	return requireCreatedID(t, rec, "email account")
}

// --- email forwarder ---

func emailForwarderBody(source string) string {
	return fmt.Sprintf(`{"source":%q,"destination":%q}`, source, source+"@other.example.com")
}

func createEmailForwarder(t *testing.T, router *chi.Mux, token, domainID, source string) string {
	t.Helper()
	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/email-forwarders", emailForwarderBody(source))
	return requireCreatedID(t, rec, "email forwarder")
}

// --- database ---

func databaseBody(name string) string {
	return fmt.Sprintf(`{"name":%q,"engine":"mariadb","username":%q}`, name, name+"_u")
}

func createDatabase(t *testing.T, router *chi.Mux, token, name string) string {
	t.Helper()
	rec := doJSON(t, router, token, "POST", "/databases", databaseBody(name))
	if rec.Code != 201 {
		t.Fatalf("expected 201 creating database within limit, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Database struct {
				ID string `json:"id"`
			} `json:"database"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode database create response: %v", err)
	}
	if resp.Data.Database.ID == "" {
		t.Fatalf("expected database id in response, got %s", rec.Body.String())
	}
	return resp.Data.Database.ID
}

// --- database user ---

func databaseUserBody(username string) string {
	return fmt.Sprintf(`{"engine":"mariadb","username":%q}`, username)
}

func createDatabaseUser(t *testing.T, router *chi.Mux, token, username string) string {
	t.Helper()
	rec := doJSON(t, router, token, "POST", "/database-users", databaseUserBody(username))
	if rec.Code != 201 {
		t.Fatalf("expected 201 creating database user within limit, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode database user create response: %v", err)
	}
	if resp.Data.User.ID == "" {
		t.Fatalf("expected database user id in response, got %s", rec.Body.String())
	}
	return resp.Data.User.ID
}

// TestDomainCountLimitEnforced proves max_domains blocks new domains once
// the plan's ceiling is reached.
func TestDomainCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)

	// setupAccountRouter already created one (main) domain for the
	// account, so max_domains=2 allows exactly one more addon domain
	// before the limit trips.
	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxDomains = 2 })
	assignPlan(t, db, accountID, plan.ID)

	domainID := createAddonDomain(t, router, token)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM domains WHERE id=$1`, domainID) //nolint:errcheck
	})

	rec := doJSON(t, router, token, "POST", "/domains", addonDomainBody())
	requireLimitReached(t, rec, "domain")
}

// TestParkedDomainCountLimitEnforced proves max_parked_domains blocks new
// parked domains once the plan's ceiling is reached, independent of the
// general max_domains ceiling (kept generous here so it cannot be the one
// that trips).
func TestParkedDomainCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	mainID := mainDomainID(t, db, accountID)

	plan := createLimitPlan(t, db, func(p *models.Plan) {
		p.MaxDomains = 10
		p.MaxParkedDomains = 2
	})
	assignPlan(t, db, accountID, plan.ID)

	var parkedIDs []string
	for i := 0; i < 2; i++ {
		parkedIDs = append(parkedIDs, createParkedDomain(t, router, token, mainID))
	}
	t.Cleanup(func() {
		for _, id := range parkedIDs {
			db.Exec(`DELETE FROM domains WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/domains", parkedDomainBody(mainID))
	requireLimitReached(t, rec, "parked domain")
}

// TestSubdomainCountLimitEnforced proves max_subdomains blocks new
// subdomains under a domain once the plan's ceiling is reached.
func TestSubdomainCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxSubdomains = 2 })
	assignPlan(t, db, accountID, plan.ID)

	var subIDs []string
	for i := 0; i < 2; i++ {
		prefix := fmt.Sprintf("sub%d%s", i, shortSuffix())
		subIDs = append(subIDs, createSubdomain(t, router, token, domainID, prefix))
	}
	t.Cleanup(func() {
		for _, id := range subIDs {
			db.Exec(`DELETE FROM subdomains WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/subdomains", subdomainBody("subover"+shortSuffix()))
	requireLimitReached(t, rec, "subdomain")
}

// TestEmailAccountCountLimitEnforced proves max_email_accounts blocks new
// mailboxes once the plan's ceiling is reached.
func TestEmailAccountCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxEmailAccounts = 2 })
	assignPlan(t, db, accountID, plan.ID)

	var emailIDs []string
	for i := 0; i < 2; i++ {
		localPart := fmt.Sprintf("mbox%d%s", i, shortSuffix())
		emailIDs = append(emailIDs, createEmailAccount(t, router, token, domainID, localPart))
	}
	t.Cleanup(func() {
		for _, id := range emailIDs {
			db.Exec(`DELETE FROM email_accounts WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/email-accounts", emailAccountBody("mboxover"+shortSuffix()))
	requireLimitReached(t, rec, "email account")
}

// TestEmailForwarderCountLimitEnforced proves max_email_forwarders blocks
// new forwarders once the plan's ceiling is reached.
func TestEmailForwarderCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxEmailForwarders = 2 })
	assignPlan(t, db, accountID, plan.ID)

	var fwdIDs []string
	for i := 0; i < 2; i++ {
		source := fmt.Sprintf("fwd%d%s", i, shortSuffix())
		fwdIDs = append(fwdIDs, createEmailForwarder(t, router, token, domainID, source))
	}
	t.Cleanup(func() {
		for _, id := range fwdIDs {
			db.Exec(`DELETE FROM email_forwarders WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/email-forwarders", emailForwarderBody("fwdover"+shortSuffix()))
	requireLimitReached(t, rec, "email forwarder")
}

// TestDatabaseCountLimitEnforced proves max_databases blocks new
// databases once the plan's ceiling is reached.
func TestDatabaseCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxDatabases = 2 })
	assignPlan(t, db, accountID, plan.ID)

	prefix := accountDatabasePrefix(t, router, token)
	var dbIDs []string
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf("%sldb%d%s", prefix, i, shortSuffix())
		dbIDs = append(dbIDs, createDatabase(t, router, token, name))
	}
	t.Cleanup(func() {
		for _, id := range dbIDs {
			db.Exec(`DELETE FROM databases WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/databases", databaseBody(prefix+"ldbover"+shortSuffix()))
	requireLimitReached(t, rec, "database")
}

// TestDatabaseUserCountLimitEnforced proves max_database_users blocks new
// database users once the plan's ceiling is reached.
func TestDatabaseUserCountLimitEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxDatabaseUsers = 2 })
	assignPlan(t, db, accountID, plan.ID)

	prefix := accountDatabasePrefix(t, router, token)
	var userIDs []string
	for i := 0; i < 2; i++ {
		username := fmt.Sprintf("%sldu%d%s", prefix, i, shortSuffix())
		userIDs = append(userIDs, createDatabaseUser(t, router, token, username))
	}
	t.Cleanup(func() {
		for _, id := range userIDs {
			db.Exec(`DELETE FROM database_users WHERE id=$1`, id) //nolint:errcheck
		}
	})

	rec := doJSON(t, router, token, "POST", "/database-users", databaseUserBody(prefix+"lduover"+shortSuffix()))
	requireLimitReached(t, rec, "database user")
}

// raceCreates fires n create requests at the router at the same instant and
// returns every response. request(i) builds the i-th request's method, path
// and body so each one carries a distinct resource name.
func raceCreates(t *testing.T, router *chi.Mux, token string, n int, request func(i int) (string, string, string)) []*httptest.ResponseRecorder {
	t.Helper()
	recs := make([]*httptest.ResponseRecorder, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		method, path, body := request(i)
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		wg.Add(1)
		go func(i int, req *http.Request) {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			recs[i] = rec
		}(i, req)
	}
	close(start)
	wg.Wait()
	return recs
}

// TestConcurrentCreatesStopAtPlanLimit proves the count limits hold when
// requests race: a burst far larger than the remaining capacity creates
// exactly that many rows and turns every other request away with the usual
// 403 "limit reached", instead of letting each request pass its count check
// before any of them inserts.
func TestConcurrentCreatesStopAtPlanLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	const burst = 12
	const limit = 3

	cases := []struct {
		name  string
		plan  func(p *models.Plan)
		table string
		// existing is how many counted rows the fresh account already
		// has before the burst (its main domain, for domain limits).
		existing int
		request  func(domainID, dbPrefix string) func(i int) (string, string, string)
		where    string
	}{
		{
			name: "domain", table: "domains", existing: 1,
			plan: func(p *models.Plan) { p.MaxDomains = limit },
			request: func(string, string) func(int) (string, string, string) {
				return func(int) (string, string, string) { return "POST", "/domains", addonDomainBody() }
			},
			where: "status <> 'deleted'",
		},
		{
			name: "parked domain", table: "domains",
			plan: func(p *models.Plan) { p.MaxDomains = 100; p.MaxParkedDomains = limit },
			request: func(domainID, _ string) func(int) (string, string, string) {
				return func(int) (string, string, string) { return "POST", "/domains", parkedDomainBody(domainID) }
			},
			where: "status <> 'deleted' AND type = 'parked'",
		},
		{
			name: "subdomain", table: "subdomains",
			plan: func(p *models.Plan) { p.MaxSubdomains = limit },
			request: func(domainID, _ string) func(int) (string, string, string) {
				return func(i int) (string, string, string) {
					return "POST", "/domains/" + domainID + "/subdomains", subdomainBody(fmt.Sprintf("race%d%s", i, shortSuffix()))
				}
			},
			where: "status <> 'deleted'",
		},
		{
			name: "email account", table: "email_accounts",
			plan: func(p *models.Plan) { p.MaxEmailAccounts = limit },
			request: func(domainID, _ string) func(int) (string, string, string) {
				return func(i int) (string, string, string) {
					return "POST", "/domains/" + domainID + "/email-accounts", emailAccountBody(fmt.Sprintf("race%d%s", i, shortSuffix()))
				}
			},
			where: "status <> 'deleted'",
		},
		{
			name: "email forwarder", table: "email_forwarders",
			plan: func(p *models.Plan) { p.MaxEmailForwarders = limit },
			request: func(domainID, _ string) func(int) (string, string, string) {
				return func(i int) (string, string, string) {
					return "POST", "/domains/" + domainID + "/email-forwarders", emailForwarderBody(fmt.Sprintf("race%d%s", i, shortSuffix()))
				}
			},
			where: "TRUE",
		},
		{
			name: "database", table: "databases",
			plan: func(p *models.Plan) { p.MaxDatabases = limit },
			request: func(_, dbPrefix string) func(int) (string, string, string) {
				return func(i int) (string, string, string) {
					return "POST", "/databases", databaseBody(fmt.Sprintf("%srace%d%s", dbPrefix, i, shortSuffix()))
				}
			},
			where: "TRUE",
		},
		{
			name: "database user", table: "database_users",
			plan: func(p *models.Plan) { p.MaxDatabaseUsers = limit },
			request: func(_, dbPrefix string) func(int) (string, string, string) {
				return func(i int) (string, string, string) {
					return "POST", "/database-users", databaseUserBody(fmt.Sprintf("%srace%d%s", dbPrefix, i, shortSuffix()))
				}
			},
			where: "TRUE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router, db, userID, accountID := setupAccountRouter(t)
			t.Cleanup(func() { db.Close() }) //nolint:errcheck
			token := accountToken(t, userID)
			domainID := mainDomainID(t, db, accountID)

			plan := createLimitPlan(t, db, tc.plan)
			assignPlan(t, db, accountID, plan.ID)
			// #nosec G202 -- table and where come from the fixed case table above.
			countQuery := "SELECT COUNT(*) FROM " + tc.table + " WHERE account_id = $1 AND " + tc.where
			t.Cleanup(func() {
				// Only the burst's rows go; the main domain belongs to
				// setupAccountRouter's account.
				// #nosec G202 -- table comes from the fixed case table above.
				db.Exec("DELETE FROM "+tc.table+" WHERE account_id = $1 AND id::text <> $2", accountID, domainID) //nolint:errcheck
			})

			recs := raceCreates(t, router, token, burst, tc.request(domainID, accountDatabasePrefix(t, router, token)))

			created := 0
			for _, rec := range recs {
				switch rec.Code {
				case 201:
					created++
				case 403:
					var resp struct {
						Error string `json:"error"`
					}
					if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil || !strings.Contains(resp.Error, "limit reached") {
						t.Errorf("403 without a limit message: %q (%v)", resp.Error, err)
					}
				default:
					t.Errorf("unexpected status %d: %s", rec.Code, rec.Body.String())
				}
			}
			if want := limit - tc.existing; created != want {
				t.Errorf("created %d %ss in a burst of %d, want exactly %d", created, tc.name, burst, want)
			}
			var total int
			if err := db.QueryRowContext(t.Context(), countQuery, accountID).Scan(&total); err != nil {
				t.Fatalf("count %s rows: %v", tc.table, err)
			}
			if total != limit {
				t.Errorf("account holds %d %s rows, want the plan limit %d", total, tc.table, limit)
			}
		})
	}
}

// TestInstallWordPressStopsAtDatabaseLimit covers the one database create
// path that never consulted max_databases: a WordPress install at the limit
// must be refused before it stores a row or reaches the agent.
func TestInstallWordPressStopsAtDatabaseLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	router := accountRouterWithInstallDialerOpts(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
		return nil, errors.New("the agent must not be dialled over the limit")
	})

	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxDatabases = 1 })
	assignPlan(t, db, accountID, plan.ID)
	existing := &models.Database{AccountID: accountID, Name: "wpl" + shortSuffix(), Engine: "mariadb", Username: "wpl" + shortSuffix()}
	if err := repo.NewDatabaseRepo(db).Create(t.Context(), existing); err != nil {
		t.Fatalf("seed database: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM databases WHERE account_id=$1`, accountID) //nolint:errcheck
	})

	body := `{"path":"/","title":"Blog","admin_user":"admin","admin_email":"admin@example.com","admin_password":"correct-horse-battery"}`
	rec := doJSON(t, router, token, "POST", "/domains/"+mainDomainID(t, db, accountID)+"/install/wordpress", body)
	requireLimitReached(t, rec, "wordpress database")

	var total int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM databases WHERE account_id=$1`, accountID).Scan(&total); err != nil {
		t.Fatalf("count databases: %v", err)
	}
	if total != 1 {
		t.Errorf("account holds %d databases after a refused install, want 1", total)
	}
}

func TestConcurrentSharedInstallsReuseLastDatabaseSlot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	plan := createLimitPlan(t, db, func(p *models.Plan) { p.MaxDatabases = 1 })
	assignPlan(t, db, accountID, plan.ID)
	placeAccountOnAgentNode(t, db, accountID)
	stub := &installAgentStub{}
	router := accountRouterWithInstallDialer(t, db, startInstallAgentStub(t, stub))
	slug := "shared-limit-" + shortSuffix()
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	domainID := mainDomainID(t, db, accountID)
	token := accountToken(t, userID)

	// Hold the account until both requests have reached the limit guard.
	// Neither request can observe a committed shared database beforehand.
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = repo.NewAccountRepo(tx).FindByIDForUpdate(t.Context(), accountID)
	require.NoError(t, err)
	const burst = 2
	var recs []*httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		recs = raceCreates(t, router, token, burst, func(i int) (string, string, string) {
			return "POST", "/domains/" + domainID + "/apps/" + slug + "/install",
				installBodyWithDB(map[string]string{"site_title": "Shared"}, fmt.Sprintf("/site-%d", i), "small", map[string]any{"source": "managed"}).String()
		})
	}()
	defer func() {
		tx.Rollback() //nolint:errcheck
		<-done
	}()
	require.Eventually(t, func() bool {
		var waiting int
		err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			AND query LIKE '%FROM accounts%FOR NO KEY UPDATE%'`).Scan(&waiting)
		return err == nil && waiting == burst
	}, 10*time.Second, 10*time.Millisecond, "both installs must wait on the account")
	require.NoError(t, tx.Commit())
	<-done
	for _, rec := range recs {
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	}
	rows, err := repo.NewDatabaseRepo(db).ListByAccount(t.Context(), accountID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "__shared__", rows[0].InstallPath)
	var installs int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM installed_apps WHERE database_id=$1`, rows[0].ID).Scan(&installs))
	require.Equal(t, burst, installs, "both installs must retain the same database")
	require.Len(t, stub.snapInstallReqs(), burst)
}

func TestFailedSharedInstallCannotRemoveConcurrentDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	placeAccountOnAgentNode(t, db, accountID)
	firstStarted, releaseFirst := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer release()
	router := accountRouterWithInstallDialerOpts(t, db, func(uuid.UUID, string) (*agentclient.Client, error) {
		return agentclient.Dial("unused:1", agentclient.DialOptions{Insecure: true, Extra: []grpc.DialOption{
			grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				switch method {
				case agentv1.ProvisioningService_ApplyChange_FullMethodName:
					reply.(*agentv1.ChangeResult).Success = true
				case agentv1.AppInstallerService_InstallApp_FullMethodName:
					if req.(*agentv1.InstallAppRequest).Inputs["site_title"] == "Fail" {
						close(firstStarted)
						<-releaseFirst
						return errors.New("install rejected")
					}
					reply.(*agentv1.InstallAppResponse).JobId = "successful-install"
				default:
					return fmt.Errorf("unexpected RPC: %s", method)
				}
				return nil
			}),
		}})
	})
	slug := "shared-failure-" + shortSuffix()
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	domainID := mainDomainID(t, db, accountID)
	token := accountToken(t, userID)
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	var requests sync.WaitGroup
	defer func() {
		release()
		requests.Wait()
	}()
	install := func(title, path string, done chan<- *httptest.ResponseRecorder) {
		defer requests.Done()
		done <- doInstall(t, router, token, domainID, slug,
			installBodyWithDB(map[string]string{"site_title": title}, path, "small", map[string]any{"source": "managed"}))
	}
	requests.Add(1)
	go install("Fail", "/fail", first)
	select {
	case <-firstStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("first install did not reach the agent")
	}
	requests.Add(1)
	go install("Succeed", "/succeed", second)
	var secondRec *httptest.ResponseRecorder
	// The second request either finishes before the failed RPC, or waits
	// for its transaction. Both interleavings must retain the successful DB.
	require.Eventually(t, func() bool {
		select {
		case secondRec = <-second:
			return true
		default:
			var waiting int
			err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND query LIKE '%FROM accounts%FOR NO KEY UPDATE%'`).Scan(&waiting)
			return err == nil && waiting > 0
		}
	}, 10*time.Second, 10*time.Millisecond)
	release()
	require.Equal(t, http.StatusBadGateway, (<-first).Code)
	if secondRec == nil {
		secondRec = <-second
	}
	require.Equal(t, http.StatusAccepted, secondRec.Code, secondRec.Body.String())
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM installed_apps i
		JOIN databases d ON d.id=i.database_id WHERE i.account_id=$1 AND i.agent_job_id='successful-install'`, accountID).Scan(&count))
	require.Equal(t, 1, count, "failed install must not detach the successful install from its database")
}

func TestSharedInstallWithSingleDatabaseConnection(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	placeAccountOnAgentNode(t, db, accountID)
	router := accountRouterWithInstallDialer(t, db, startInstallAgentStub(t, &installAgentStub{}))
	slug := "shared-pool-" + shortSuffix()
	seedInstallCatalogEntry(t, db, slug, makeSharedDBManifest(slug), true)
	domainID := mainDomainID(t, db, accountID)
	token := accountToken(t, userID)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := httptest.NewRequest("POST", "/domains/"+domainID+"/apps/"+slug+"/install",
		installBodyWithDB(map[string]string{"site_title": "One connection"}, "/site", "small", map[string]any{"source": "managed"})).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
}

// A name whose earlier zone removal is unconfirmed is refused with the
// deletion reason before anything is committed.
func TestAddDomainRefusesPendingZoneDeletion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	name := "gone-" + shortSuffix() + ".example.com"
	deletion := uuid.New()
	_, err := db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, $2, $3, $4, false, false, 'none')`, deletion, name, uuid.New(), uuid.New())
	require.NoError(t, err)
	t.Cleanup(func() { db.Exec(`DELETE FROM dns_cluster_tombstones WHERE deletion_id = $1`, deletion) }) //nolint:errcheck

	body, _ := json.Marshal(map[string]string{"name": name, "type": "addon"})
	rec := doJSON(t, router, token, "POST", "/domains", string(body))
	require.Equalf(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	require.Contains(t, rec.Body.String(), `"dns_zone_deletion_pending"`)
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM domains WHERE name = $1`, name).Scan(&n))
	require.Zero(t, n)
}
