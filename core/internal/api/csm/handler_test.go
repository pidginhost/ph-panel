package csm

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The handler stores the finding and nothing else: alerting is the
// csm_finding evaluator rule's job, which also resolves quiet findings.
func TestHandleFinding_VerifiesSignatureAndPersists(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	body := []byte(`{
		"hostname":"node1.example.com",
		"timestamp":"2026-05-05T10:00:00Z",
		"finding":{
			"severity":2,
			"check":"waf_rules",
			"message":"WAF disabled",
			"details":"rule set missing",
			"source_ip":"203.0.113.9",
			"tenant_id":"tenant-1",
			"domain":"example.com"
		}
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/findings", bytes.NewReader(body))
	req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.Len(t, store.findings, 1)
	assert.Equal(t, "waf_rules", store.findings[0].Check)
	assert.Equal(t, "203.0.113.9", store.findings[0].SourceIP)
	assert.Equal(t, "203.0.113.9", store.findings[0].Attacker)
	assert.Equal(t, remoteFindingID("waf_rules:WAF disabled:"+detailsHash("rule set missing")), store.findings[0].RemoteFindingID)
}

// CSM sends a still-present condition again after its own re-alert window.
// The repeat must land on the row it already has, whatever its timestamp.
func TestHandleFinding_RepeatsLandOnOneRow(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	send := func(ts, details string) map[string]any {
		body := []byte(`{"hostname":"node1.example.com","timestamp":"` + ts + `","finding":{
			"severity":1,"check":"perf_memory","message":"OOM killer invoked",
			"details":"` + details + `","dedup_key":"oom:lsphp","timestamp":"` + ts + `"}}`)
		req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/findings", bytes.NewReader(body))
		req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		var resp struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp.Data
	}

	first := send("2026-05-05T10:00:00Z", "Killed process 111 (lsphp)")
	second := send("2026-05-06T11:00:00Z", "Killed process 222 (lsphp)")

	assert.Equal(t, true, first["inserted"])
	assert.Equal(t, false, second["inserted"])
	assert.Equal(t, first["id"], second["id"])
	require.Len(t, store.rows, 1)
}

// CSM names the tenant by hosting username (tenant_id, then cp_user) and
// domain. The panel resolves them to the account on the reporting node and
// announces a new finding for that account once.
func TestHandleFinding_AttributesTheAccountOnTheReportingNode(t *testing.T) {
	nodeID := uuid.New()
	accountID := uuid.New()
	store := newFakeStore(nodeID)
	store.accountID = &accountID
	var emitted []service.Event
	events := service.NewEventDispatcher()
	events.On(service.EventSecurityFinding, func(_ context.Context, e service.Event) { emitted = append(emitted, e) })
	r := chi.NewRouter()
	r.Route("/api/csm", NewHandler(store).WithEvents(events).Routes)

	body := []byte(`{"hostname":"node1.example.com","finding":{"severity":2,"check":"webshell",
		"message":"webshell found","tenant_id":"alice","cp_user":"alice2","domain":"Shop.Example.COM."}}`)
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/findings", bytes.NewReader(body))
		req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	}

	require.Len(t, store.resolveCalls, 2)
	assert.Equal(t, nodeID, store.resolveCalls[0].nodeID)
	assert.Equal(t, []string{"alice", "alice2"}, store.resolveCalls[0].usernames)
	assert.Equal(t, "shop.example.com", store.resolveCalls[0].domain)
	require.Len(t, store.findings, 2)
	assert.Equal(t, &accountID, store.findings[0].AccountID)
	assert.Equal(t, "alice", store.findings[0].TenantID, "the raw tenant text is kept")
	require.Len(t, emitted, 1, "only the first sighting is announced")
	assert.Equal(t, accountID, emitted[0].AccountID)
}

// A finding no account on the node owns is stored without one and is not
// announced to any account.
func TestHandleFinding_UnattributedFindingIsNotAnnounced(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	var emitted []service.Event
	events := service.NewEventDispatcher()
	events.On(service.EventSecurityFinding, func(_ context.Context, e service.Event) { emitted = append(emitted, e) })
	r := chi.NewRouter()
	r.Route("/api/csm", NewHandler(store).WithEvents(events).Routes)

	body := []byte(`{"hostname":"node1.example.com","finding":{"severity":2,"check":"ssh_bruteforce","message":"x","source_ip":"203.0.113.7"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/findings", bytes.NewReader(body))
	req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.Len(t, store.resolveCalls, 1)
	assert.Empty(t, store.resolveCalls[0].usernames)
	assert.Empty(t, store.resolveCalls[0].domain)
	require.Len(t, store.findings, 1)
	assert.Nil(t, store.findings[0].AccountID)
	assert.Empty(t, emitted)
}

func TestHandleFinding_RejectsBadSignature(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	body := []byte(`{"hostname":"node1.example.com","finding":{"severity":1,"check":"suspicious_crontab","message":"bad cron"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/csm/agents/"+nodeID.String()+"/findings", bytes.NewReader(body))
	req.Header.Set("X-CSM-Signature", sign(body, "wrong-secret"))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, store.findings)
}

func TestHandleFinding_CanAuthenticateByHostnameForCompatibilityRoute(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	body := []byte(`{"hostname":"node1.example.com","finding":{"severity":0,"check":"waf_status","message":"warning"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/csm/findings", bytes.NewReader(body))
	req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.Len(t, store.findings, 1)
	assert.Equal(t, nodeID, store.findings[0].NodeID)
}

func TestHandleFinding_AmbiguousHostnameReturnsConflict(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	store.ambiguousHostname = true
	router := testRouter(store)
	body := []byte(`{"hostname":"node1.example.com","finding":{"severity":0,"check":"waf_status","message":"warning"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/csm/findings", bytes.NewReader(body))
	req.Header.Set("X-CSM-Signature", sign(body, store.secrets.WebhookHMAC))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
}

// CSM quarantines a finding the panel refuses with 400, 413 or 422. A node
// id in the path that is not a UUID is a routing or configuration error,
// not a bad finding, so it answers 404 and CSM keeps the finding queued.
// A bad body on a good path is still 400; an unknown node is still 401.
func TestMalformedNodeIDIsNotFound(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	post := func(path string, body []byte, secret string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("X-CSM-Signature", sign(body, secret))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	errorOf := func(rec *httptest.ResponseRecorder) string {
		var env struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), rec.Body.String())
		return env.Error
	}
	finding := []byte(`{"hostname":"node1.example.com","finding":{"severity":1,"check":"x","message":"y"}}`)
	verdict := verdictBody("203.0.113.20", testNonce, time.Now().Unix())

	for _, c := range []struct {
		path   string
		body   []byte
		secret string
	}{
		{"/api/csm/agents/not-a-uuid/findings", finding, store.secrets.WebhookHMAC},
		{"/api/csm/agents/not-a-uuid/findings", []byte(`{`), store.secrets.WebhookHMAC},
		{"/api/csm/agents/not-a-uuid/verdict", verdict, store.secrets.VerdictHMAC},
		{"/api/csm/agents/not-a-uuid/verdict", []byte(`{`), store.secrets.VerdictHMAC},
		{"/api/csm/agents/" + uuid.Nil.String() + "/findings", finding, store.secrets.WebhookHMAC},
		{"/api/csm/agents/" + uuid.Nil.String() + "/findings", []byte(`{`), store.secrets.WebhookHMAC},
		{"/api/csm/agents/" + uuid.Nil.String() + "/verdict", verdict, store.secrets.VerdictHMAC},
	} {
		rec := post(c.path, c.body, c.secret)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s", c.path, c.body)
		assert.Equal(t, "invalid_node_id", errorOf(rec), c.path)
	}

	rec := post("/api/csm/agents/"+nodeID.String()+"/findings", []byte(`{`), store.secrets.WebhookHMAC)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "invalid_request_body", errorOf(rec))
	rec = post("/api/csm/agents/"+nodeID.String()+"/verdict", []byte(`{`), store.secrets.VerdictHMAC)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "invalid_request_body", errorOf(rec))

	unknown := uuid.NewString()
	rec = post("/api/csm/agents/"+unknown+"/findings", finding, store.secrets.WebhookHMAC)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "unknown_csm_agent", errorOf(rec))
	rec = post("/api/csm/agents/"+unknown+"/verdict", verdict, store.secrets.VerdictHMAC)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "unknown_csm_agent", errorOf(rec))
	assert.Empty(t, store.findings)
	assert.Empty(t, store.verdicts)
}

// Fleet scoring moved to a separate service: the panel answers no
// threat-intel lookups, with or without a bearer token.
func TestThreatIntelLookupIsNotServed(t *testing.T) {
	nodeID := uuid.New()
	store := newFakeStore(nodeID)
	router := testRouter(store)
	req := httptest.NewRequest(http.MethodGet, "/api/csm/ti/lookup?ip=203.0.113.1", nil)
	req.Header.Set("Authorization", "Bearer upstream-secret")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func testRouter(store Store) *chi.Mux {
	r := chi.NewRouter()
	h := NewHandler(store)
	r.Route("/api/csm", h.Routes)
	return r
}

func sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

type fakeStore struct {
	secrets           *models.CSMAgentSecrets
	hostname          string
	ambiguousHostname bool
	accountID         *uuid.UUID
	resolveCalls      []resolveCall
	findings          []*models.CSMFinding
	rows              map[string]*models.CSMFinding
	verdicts          []*models.CSMVerdict
	fleetNodes        map[netip.Addr]string
}

type resolveCall struct {
	nodeID    uuid.UUID
	usernames []string
	domain    string
}

func newFakeStore(nodeID uuid.UUID) *fakeStore {
	return &fakeStore{
		hostname: "node1.example.com",
		secrets: &models.CSMAgentSecrets{
			NodeID:      nodeID,
			WebhookHMAC: "webhook-secret",
			VerdictHMAC: "verdict-secret",
		},
	}
}

func (f *fakeStore) FindAgentSecrets(_ context.Context, nodeID uuid.UUID) (*models.CSMAgentSecrets, error) {
	if nodeID == f.secrets.NodeID {
		return f.secrets, nil
	}
	return nil, repo.ErrCSMSecretsNotFound
}

func (f *fakeStore) FindAgentSecretsByHostname(_ context.Context, hostname string) (*models.CSMAgentSecrets, error) {
	if f.ambiguousHostname {
		return nil, repo.ErrCSMHostnameAmbiguous
	}
	if hostname == f.hostname {
		return f.secrets, nil
	}
	return nil, repo.ErrCSMSecretsNotFound
}

func (f *fakeStore) ResolveFindingAccount(_ context.Context, nodeID uuid.UUID, usernames []string, domain string) (*uuid.UUID, error) {
	f.resolveCalls = append(f.resolveCalls, resolveCall{nodeID: nodeID, usernames: usernames, domain: domain})
	return f.accountID, nil
}

// UpsertFinding keys rows the way the repo does: one row per node and
// remote finding id, counting repeats.
func (f *fakeStore) UpsertFinding(_ context.Context, finding *models.CSMFinding) (bool, error) {
	f.findings = append(f.findings, finding)
	if f.rows == nil {
		f.rows = map[string]*models.CSMFinding{}
	}
	key := finding.NodeID.String() + "/" + finding.RemoteFindingID
	if row, ok := f.rows[key]; ok {
		row.Occurrences++
		row.LastSeenAt = time.Now()
		finding.ID, finding.Occurrences = row.ID, row.Occurrences
		return false, nil
	}
	finding.ID = uuid.New()
	finding.FirstSeenAt = time.Now()
	finding.LastSeenAt = finding.FirstSeenAt
	finding.Occurrences = 1
	f.rows[key] = finding
	return true, nil
}

// InsertVerdict refuses a nonce already stored for the node, as the
// unique index does.
func (f *fakeStore) InsertVerdict(_ context.Context, verdict *models.CSMVerdict) error {
	for _, v := range f.verdicts {
		if v.NodeID == verdict.NodeID && v.Nonce == verdict.Nonce {
			return repo.ErrCSMVerdictReplay
		}
	}
	verdict.ID = uuid.New()
	f.verdicts = append(f.verdicts, verdict)
	return nil
}

func (f *fakeStore) FleetNodeByAddress(_ context.Context, addr netip.Addr) (string, bool, error) {
	name, ok := f.fleetNodes[addr]
	return name, ok, nil
}
