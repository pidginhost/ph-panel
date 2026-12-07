package csm

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Revoking a node must also stop its CSM: a finding or verdict request
// signed with the node's still-stored secret is refused as unknown.
func TestRevokedNodeCannotSignCSMRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL unset")
	}
	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	ctx := t.Context()

	hostname := "csm-revoke-" + uuid.NewString()[:8] + ".test"
	node := &models.Node{
		Name:        hostname,
		Hostname:    hostname,
		IPAddress:   "192.0.2.98",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	nodes := repo.NewNodeRepo(db)
	require.NoError(t, nodes.Create(ctx, node))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })

	keyring, err := crypto.NewKeyring(strings.Repeat("ab", 32), "")
	require.NoError(t, err)
	store := repo.NewCSMRepo(db, keyring)
	secrets, err := store.EnsureAgentSecrets(ctx, node.ID)
	require.NoError(t, err)
	router := testRouter(store)

	finding := []byte(`{"hostname":"` + hostname + `","timestamp":"2026-05-05T10:00:00Z",
		"finding":{"severity":1,"check":"revoke_probe","message":"probe"}}`)
	post := func(path string, body []byte, secret string, hostHeader bool) int {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("X-CSM-Signature", sign(body, secret))
		if hostHeader {
			req.Header.Set("X-CSM-Hostname", hostname)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	findingPath := "/api/csm/agents/" + node.ID.String() + "/findings"
	require.Equal(t, http.StatusAccepted, post(findingPath, finding, secrets.WebhookHMAC, false))

	require.NoError(t, nodes.Revoke(ctx, node.ID, time.Now()))

	require.Equal(t, http.StatusUnauthorized, post(findingPath, finding, secrets.WebhookHMAC, false),
		"a revoked node's finding was accepted")
	require.Equal(t, http.StatusUnauthorized, post("/api/csm/findings", finding, secrets.WebhookHMAC, true),
		"a revoked node's finding was accepted on the hostname route")
	verdict := []byte(`{"ip":"203.0.113.7","reason":"probe","nonce":"` + strings.Repeat("a", 32) +
		`","timestamp":` + strconv.FormatInt(time.Now().Unix(), 10) + `}`)
	require.Equal(t, http.StatusUnauthorized,
		post("/api/csm/agents/"+node.ID.String()+"/verdict", verdict, secrets.VerdictHMAC, false),
		"a revoked node got a verdict")

	newFinding := bytes.Replace(finding, []byte(`"message":"probe"`), []byte(`"message":"new probe"`), 1)
	for _, tc := range []struct {
		name   string
		path   string
		body   []byte
		secret string
	}{
		{"new finding", findingPath, newFinding, secrets.WebhookHMAC},
		{"repeated finding", findingPath, finding, secrets.WebhookHMAC},
		{"hostname new finding", "/api/csm/findings", newFinding, secrets.WebhookHMAC},
		{"hostname repeated finding", "/api/csm/findings", finding, secrets.WebhookHMAC},
		{"verdict", "/api/csm/agents/" + node.ID.String() + "/verdict", verdict, secrets.VerdictHMAC},
	} {
		t.Run(tc.name+" revoked after authentication", func(t *testing.T) {
			require.NoError(t, nodes.Unrevoke(ctx, node.ID))
			writes := 0
			router := testRouter(&beforeCSMWriteStore{Store: store, beforeWrite: func() {
				writes++
				require.NoError(t, nodes.Revoke(ctx, node.ID, time.Now()))
			}})
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
			req.Header.Set("X-CSM-Signature", sign(tc.body, tc.secret))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, 1, writes, "the request must pass authentication before revocation")
			require.Equal(t, http.StatusUnauthorized, rec.Code)
			require.JSONEq(t, `{"error":"unknown_csm_agent"}`, rec.Body.String())
			require.Empty(t, rec.Header().Get("X-CSM-Signature"))

			var findings, occurrences, verdicts int
			require.NoError(t, db.QueryRow(`SELECT count(*), COALESCE(sum(occurrences), 0)
				FROM csm_findings WHERE node_id = $1`, node.ID).Scan(&findings, &occurrences))
			require.Equal(t, 1, findings)
			require.Equal(t, 1, occurrences, "revocation must stop updates as well as inserts")
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM csm_verdicts WHERE node_id = $1`, node.ID).Scan(&verdicts))
			require.Zero(t, verdicts)
		})
	}

	require.NoError(t, nodes.Unrevoke(ctx, node.ID))
	require.Equal(t, http.StatusAccepted, post("/api/csm/findings", finding, secrets.WebhookHMAC, true))
	require.Equal(t, http.StatusOK,
		post("/api/csm/agents/"+node.ID.String()+"/verdict", verdict, secrets.VerdictHMAC, false))
}

// Revocation happens after authentication but before the real database write.
type beforeCSMWriteStore struct {
	Store
	beforeWrite func()
}

func (s *beforeCSMWriteStore) UpsertFinding(ctx context.Context, f *models.CSMFinding) (bool, error) {
	s.beforeWrite()
	return s.Store.UpsertFinding(ctx, f)
}

func (s *beforeCSMWriteStore) InsertVerdict(ctx context.Context, v *models.CSMVerdict) error {
	s.beforeWrite()
	return s.Store.InsertVerdict(ctx, v)
}
