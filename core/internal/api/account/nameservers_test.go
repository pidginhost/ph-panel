package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// pointedChecker answers every check as pointed at the fleet and counts
// the checks per domain, so no test sends a packet.
type pointedChecker struct {
	mu    sync.Mutex
	calls map[string]int
}

func (c *pointedChecker) Check(_ context.Context, domain string, _ []string) dnsprobe.DelegationResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[domain]++
	return dnsprobe.DelegationResult{Status: dnsprobe.DelegationPointed, ObservedNS: []string{"ns1.fleet.test", "ns2.fleet.test"}}
}

func (c *pointedChecker) callsFor(domain string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[domain]
}

type nameserverEnv struct {
	router    *chi.Mux
	db        *sql.DB
	token     string
	userID    uuid.UUID
	accountID uuid.UUID
	domainID  string
	checker   *pointedChecker
}

// newNameserverEnv builds an account router whose handler has a
// delegation service over a fake checker. Call useFleetNameservers first.
func newNameserverEnv(t *testing.T) *nameserverEnv {
	t.Helper()
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	checker := &pointedChecker{calls: map[string]int{}}
	delegation := service.NewDelegationService(db, checker, nil)
	t.Cleanup(delegation.Close)

	r := chi.NewRouter()
	r.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(db), repo.NewUserRepo(db), []string{testSecret}, nil))
	r.Use(mw.RequireRole(models.RoleAccount))
	r.Use(mw.AccountScope(db))
	account.NewHandler(db, config.Load(), service.NewAuditLogger(db), service.NewEventDispatcher(), nil).
		WithDelegation(delegation).
		Routes(r)
	return &nameserverEnv{
		router: r, db: db, token: accountToken(t, userID), userID: userID, accountID: accountID,
		domainID: mainDomainID(t, db, accountID), checker: checker,
	}
}

func (e *nameserverEnv) do(t *testing.T, method, path string) (int, http.Header, map[string]any, string) {
	t.Helper()
	rec := doJSON(t, e.router, e.token, method, path, "")
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, rec.Header(), body, rec.Body.String()
}

var delegationFields = []string{"domain_id", "name", "status", "observed_ns", "checked_at", "stale", "error"}

func requireDelegationObject(t *testing.T, obj map[string]any, domainID string) {
	t.Helper()
	for _, f := range delegationFields {
		require.Contains(t, obj, f)
	}
	require.Equal(t, domainID, obj["domain_id"])
	require.NotContains(t, obj, "node_id")
}

func TestAccountNameserversListsFleetNamesAndDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	env := newNameserverEnv(t)

	code, _, body, raw := env.do(t, http.MethodGet, "/dns/nameservers")
	require.Equal(t, http.StatusOK, code, raw)
	data := body["data"].(map[string]any)
	require.Equal(t, true, data["configured"])
	require.Equal(t, []any{"ns1.fleet.test", "ns2.fleet.test"}, data["nameservers"])
	require.NotContains(t, raw, "node_id")
	domains := data["domains"].([]any)
	require.Len(t, domains, 1)
	first := domains[0].(map[string]any)
	requireDelegationObject(t, first, env.domainID)
	require.Equal(t, dnsprobe.DelegationUnknown, first["status"])
	require.Equal(t, true, first["stale"])

	// The list queued a background check; the per-domain view picks it up.
	var view map[string]any
	require.Eventually(t, func() bool {
		code, _, body, raw := env.do(t, http.MethodGet, "/domains/"+env.domainID+"/delegation")
		require.Equal(t, http.StatusOK, code, raw)
		view = body["data"].(map[string]any)
		return view["stale"] == false
	}, 5*time.Second, 20*time.Millisecond)
	requireDelegationObject(t, view, env.domainID)
	require.Equal(t, dnsprobe.DelegationPointed, view["status"])
	require.Equal(t, []any{"ns1.fleet.test", "ns2.fleet.test"}, view["observed_ns"])
	require.NotNil(t, view["checked_at"])
}

func TestAccountNameserversUnsetIsNotConfigured(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t)
	env := newNameserverEnv(t)

	_, _, _, raw := env.do(t, http.MethodGet, "/dns/nameservers")
	require.JSONEq(t, `{"data":{"configured":false,"nameservers":[],"domains":[]}}`, raw)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/domains/" + env.domainID + "/delegation"
		if method == http.MethodPost {
			path += "/check"
		}
		code, _, _, raw := env.do(t, method, path)
		require.Equal(t, http.StatusServiceUnavailable, code, raw)
		require.JSONEq(t, `{"error":"dns_setup_required"}`, raw)
	}
}

func TestAccountDelegationForeignDomainIsNotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	env := newNameserverEnv(t)
	other := newNameserverEnv(t)
	var foreignName string
	require.NoError(t, env.db.QueryRow(`SELECT name FROM domains WHERE id = $1`, other.domainID).Scan(&foreignName))

	for _, path := range []string{"/domains/" + other.domainID + "/delegation", "/domains/" + other.domainID + "/delegation/check"} {
		method := http.MethodGet
		if path[len(path)-6:] == "/check" {
			method = http.MethodPost
		}
		code, _, _, raw := env.do(t, method, path)
		require.Equal(t, http.StatusNotFound, code, raw)
		require.JSONEq(t, `{"error":"domain_not_found"}`, raw)
	}
	require.Zero(t, env.checker.callsFor(foreignName))

	_, _, body, _ := env.do(t, http.MethodGet, "/dns/nameservers")
	for _, d := range body["data"].(map[string]any)["domains"].([]any) {
		require.NotEqual(t, other.domainID, d.(map[string]any)["domain_id"])
	}

	code, _, _, raw := env.do(t, http.MethodGet, "/domains/not-a-uuid/delegation")
	require.Equal(t, http.StatusBadRequest, code, raw)
}

func TestAccountDelegationCheckNowRateLimited(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	env := newNameserverEnv(t)
	path := "/domains/" + env.domainID + "/delegation/check"

	code, _, body, raw := env.do(t, http.MethodPost, path)
	require.Equal(t, http.StatusOK, code, raw)
	view := body["data"].(map[string]any)
	requireDelegationObject(t, view, env.domainID)
	require.Equal(t, dnsprobe.DelegationPointed, view["status"])
	require.Equal(t, false, view["stale"])
	require.NotNil(t, view["checked_at"])

	code, header, body, raw := env.do(t, http.MethodPost, path)
	require.Equal(t, http.StatusTooManyRequests, code, raw)
	retry, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err, "Retry-After %q", header.Get("Retry-After"))
	require.True(t, retry >= 1 && retry <= 60, "Retry-After %d", retry)
	// The refused check still carries the last cached result.
	cached := body["data"].(map[string]any)
	requireDelegationObject(t, cached, env.domainID)
	require.Equal(t, dnsprobe.DelegationPointed, cached["status"])
}

func TestAccountNameserversListHonoursDomainTokenScope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	env := newNameserverEnv(t)
	addon := &models.Domain{
		AccountID: env.accountID, Name: "ns-scope-" + uuid.NewString()[:8] + ".example.com",
		Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(env.db).Create(t.Context(), addon))
	t.Cleanup(func() { _, _ = env.db.Exec("DELETE FROM domains WHERE id = $1", addon.ID) })

	_, _, body, _ := env.do(t, http.MethodGet, "/dns/nameservers")
	require.Len(t, body["data"].(map[string]any)["domains"], 2)

	env.token = mintAPIToken(t, env.db, env.userID, "dns:domain:"+addon.ID.String())
	code, _, body, raw := env.do(t, http.MethodGet, "/dns/nameservers")
	require.Equal(t, http.StatusOK, code, raw)
	domains := body["data"].(map[string]any)["domains"].([]any)
	require.Len(t, domains, 1)
	require.Equal(t, addon.ID.String(), domains[0].(map[string]any)["domain_id"])
}

func TestAccountNameserversHideStagedCandidates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	env := newNameserverEnv(t)
	_, _ = env.db.Exec(`DELETE FROM dns_ns_stage_jobs`)
	t.Cleanup(func() { _, _ = env.db.Exec(`DELETE FROM dns_ns_stage_jobs`) })
	candidate := uuid.New()
	require.NoError(t, repo.CreateNSStageJob(t.Context(), env.db, &models.NSStageJob{BaseRevision: 1,
		Candidates: []uuid.UUID{candidate}, Entries: []models.NSStageEntry{
			{Name: "ns1.fleet.test", NodeID: uuid.New()}, {Name: "ns3.candidate.test", NodeID: candidate}}}))

	code, _, body, raw := env.do(t, http.MethodGet, "/dns/nameservers")
	require.Equal(t, http.StatusOK, code, raw)
	data := body["data"].(map[string]any)
	require.Equal(t, []any{"ns1.fleet.test", "ns2.fleet.test"}, data["nameservers"], "only the committed active names")
	require.NotContains(t, raw, "ns3.candidate.test")
	require.NotContains(t, raw, candidate.String())
}
