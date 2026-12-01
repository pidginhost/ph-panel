package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/api/admin"
	"github.com/pidginhost/phpanel/core/internal/auth"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// csmAgent is a node's CSMService. Every RPC answers err when it is set.
type csmAgent struct {
	agentv1.UnimplementedCSMServiceServer
	err      error
	blocks   []*agentv1.CSMBlock
	firewall bool
	gotIP    string
}

func (a *csmAgent) ListCSMBlocks(context.Context, *agentv1.ListCSMBlocksRequest) (*agentv1.ListCSMBlocksResponse, error) {
	if a.err != nil {
		return nil, a.err
	}
	return &agentv1.ListCSMBlocksResponse{Blocks: a.blocks, FirewallEnabled: a.firewall}, nil
}

func (a *csmAgent) CheckCSMBlock(_ context.Context, req *agentv1.CheckCSMBlockRequest) (*agentv1.CheckCSMBlockResponse, error) {
	a.gotIP = req.GetIp()
	if a.err != nil {
		return nil, a.err
	}
	return &agentv1.CheckCSMBlockResponse{Covering: a.blocks}, nil
}

func (a *csmAgent) UnbanCSMIP(_ context.Context, req *agentv1.UnbanCSMIPRequest) (*agentv1.UnbanCSMIPResponse, error) {
	a.gotIP = req.GetIp()
	if a.err != nil {
		return nil, a.err
	}
	return &agentv1.UnbanCSMIPResponse{Removed: a.blocks}, nil
}

func startCSMAgent(t *testing.T, agent agentv1.CSMServiceServer) service.AgentDialer {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterCSMServiceServer(srv, agent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-done
	})
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///csm-bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
}

func setupSecurityRouter(t *testing.T, agent agentv1.CSMServiceServer) (*chi.Mux, *sql.DB, string, *service.AuditLogger) {
	t.Helper()
	dial := startCSMAgent(t, agent)
	r, db, ownerID, _, audit := setupTestRouterWith(t, func(h *admin.Handler) { h.WithApplyDialer(dial) })
	return r, db, ownerToken(t, ownerID), audit
}

func doJSON(t *testing.T, r http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var payload bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&payload).Encode(body))
	}
	req := httptest.NewRequest(method, path, &payload)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env), rec.Body.String())
	return env.Error
}

// seedSecurityAccount inserts an account on nodeID and returns its id and
// username.
func seedSecurityAccount(t *testing.T, db *sql.DB, nodeID uuid.UUID) (uuid.UUID, string) {
	t.Helper()
	userID, resellerID, accountID := uuid.New(), uuid.New(), uuid.New()
	suffix := uuid.NewString()[:8]
	username := "sec" + suffix
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
		userID, username, username+"@sec.test", resellerID, "sec-r-"+suffix, "sec-r-"+suffix+"@sec.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		accountID, userID, resellerID, nodeID, username+".test", "/home/"+username)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
	})
	return accountID, username
}

func seedSecurityFinding(t *testing.T, db *sql.DB, f models.CSMFinding) {
	t.Helper()
	if f.RemoteFindingID == "" {
		f.RemoteFindingID = uuid.NewString()
	}
	f.Payload = json.RawMessage(`{}`)
	f.OccurredAt = time.Now().UTC()
	_, err := repo.NewCSMRepo(db, nil).UpsertFinding(t.Context(), &f)
	require.NoError(t, err)
}

// testAttacker is an address no other test reports.
func testAttacker() string {
	return fmt.Sprintf("198.18.%d.%d", rand.IntN(256), rand.IntN(256))
}

type findingsPage struct {
	Items []struct {
		ID              string  `json:"id"`
		NodeID          string  `json:"node_id"`
		NodeHostname    string  `json:"node_hostname"`
		Check           string  `json:"check"`
		Severity        int     `json:"severity"`
		Attacker        string  `json:"attacker"`
		AccountID       *string `json:"account_id"`
		AccountUsername string  `json:"account_username"`
		TenantID        string  `json:"tenant_id"`
		Occurrences     int     `json:"occurrences"`
		LastSeenAt      string  `json:"last_seen_at"`
	} `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func TestSecurityFindings_FiltersAndNames(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, token, _ := setupSecurityRouter(t, &csmAgent{})
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)
	accountID, username := seedSecurityAccount(t, db, nodeID)
	attacker := testAttacker()
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeID, Check: "webshell", Severity: 2, AccountID: &accountID, TenantID: username})
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeID, Check: "ssh_bruteforce", Severity: 1, Attacker: attacker})
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeID, Check: "waf_status", Severity: 0})

	list := func(query string) findingsPage {
		t.Helper()
		rec := doJSON(t, r, http.MethodGet, "/security/findings?node_id="+nodeID.String()+query, token, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page findingsPage
		decodeData(t, rec.Body.Bytes(), &page)
		return page
	}

	all := list("")
	require.Equal(t, 3, all.Total)
	require.Len(t, all.Items, 3)
	assert.Equal(t, 100, all.Limit)
	byCheck := map[string]int{}
	for i, item := range all.Items {
		byCheck[item.Check] = i
		assert.Equal(t, nodeID.String(), item.NodeID)
		assert.NotEmpty(t, item.NodeHostname)
	}
	webshell := all.Items[byCheck["webshell"]]
	require.NotNil(t, webshell.AccountID)
	assert.Equal(t, accountID.String(), *webshell.AccountID)
	assert.Equal(t, username, webshell.AccountUsername)
	assert.Equal(t, attacker, all.Items[byCheck["ssh_bruteforce"]].Attacker)

	assert.Equal(t, 2, list("&min_severity=1").Total)
	assert.Equal(t, 1, list("&min_severity=2").Total)
	assert.Equal(t, 1, list("&check=waf_status").Total)
	assert.Equal(t, 1, list("&attacker="+attacker).Total)
	assert.Equal(t, 1, list("&account_id="+accountID.String()).Total)
	assert.Equal(t, 0, list("&since="+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)).Total)
	page := list("&limit=1&offset=1")
	assert.Equal(t, 3, page.Total)
	assert.Len(t, page.Items, 1)
	assert.Equal(t, 1, page.Offset)

	for query, code := range map[string]string{
		"node_id=nope":     "invalid_node_id",
		"account_id=nope":  "invalid_account_id",
		"min_severity=x":   "invalid_min_severity",
		"since=yesterday":  "invalid_since",
		"limit=-1":         "invalid_limit",
		"offset=x":         "invalid_offset",
		"min_severity=-1":  "invalid_min_severity",
		"since=2026-13-01": "invalid_since",
	} {
		rec := doJSON(t, r, http.MethodGet, "/security/findings?"+query, token, nil)
		assert.Equal(t, http.StatusBadRequest, rec.Code, query)
		assert.Equal(t, code, errorCode(t, rec), query)
	}
}

type attackerEntry struct {
	Attacker    string   `json:"attacker"`
	NodeCount   int      `json:"node_count"`
	Findings    int      `json:"findings"`
	Occurrences int      `json:"occurrences"`
	MaxSeverity int      `json:"max_severity"`
	FirstSeen   string   `json:"first_seen"`
	LastSeen    string   `json:"last_seen"`
	Checks      []string `json:"checks"`
}

// The fleet view groups findings by attacker across nodes, the spread
// first, and leaves out findings older than its window.
func TestSecurityAttackers_GroupsAcrossNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, token, _ := setupSecurityRouter(t, &csmAgent{})
	nodeA, cleanupA := seedFleetNode(t, db, nil)
	t.Cleanup(cleanupA)
	nodeB, cleanupB := seedFleetNode(t, db, nil)
	t.Cleanup(cleanupB)
	spread, local := testAttacker(), testAttacker()
	for local == spread {
		local = testAttacker()
	}
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeA, Check: "ssh_bruteforce", Severity: 1, Attacker: spread})
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeB, Check: "mail_bruteforce", Severity: 2, Attacker: spread})
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeA, Check: "ftp_bruteforce", Severity: 1, Attacker: local, RemoteFindingID: "local-" + local})
	seedSecurityFinding(t, db, models.CSMFinding{NodeID: nodeA, Check: "old_check", Severity: 2, Attacker: local, RemoteFindingID: "old-" + local})
	_, err := db.Exec(`UPDATE csm_findings SET last_seen_at = NOW() - INTERVAL '2 days' WHERE remote_finding_id = $1`, "old-"+local)
	require.NoError(t, err)

	rec := doJSON(t, r, http.MethodGet, "/security/attackers?limit=1000", token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page struct {
		Items []attackerEntry `json:"items"`
		Total int             `json:"total"`
	}
	decodeData(t, rec.Body.Bytes(), &page)
	assert.GreaterOrEqual(t, page.Total, 2)
	idx := func(addr string) int {
		return slices.IndexFunc(page.Items, func(e attackerEntry) bool { return e.Attacker == addr })
	}
	require.GreaterOrEqual(t, idx(spread), 0)
	require.GreaterOrEqual(t, idx(local), 0)
	assert.Less(t, idx(spread), idx(local), "the attacker seen on more nodes sorts first")

	s := page.Items[idx(spread)]
	assert.Equal(t, 2, s.NodeCount)
	assert.Equal(t, 2, s.Findings)
	assert.Equal(t, 2, s.Occurrences)
	assert.Equal(t, 2, s.MaxSeverity)
	assert.Equal(t, []string{"mail_bruteforce", "ssh_bruteforce"}, s.Checks)
	assert.NotEmpty(t, s.FirstSeen)
	assert.NotEmpty(t, s.LastSeen)

	l := page.Items[idx(local)]
	assert.Equal(t, 1, l.NodeCount)
	assert.Equal(t, []string{"ftp_bruteforce"}, l.Checks, "a finding past the 24h default window is left out")
	assert.Equal(t, 1, l.MaxSeverity)

	rec = doJSON(t, r, http.MethodGet, "/security/attackers?limit=1000&since="+
		time.Now().Add(-72*time.Hour).UTC().Format(time.RFC3339), token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	decodeData(t, rec.Body.Bytes(), &page)
	require.GreaterOrEqual(t, idx(local), 0)
	assert.Equal(t, []string{"ftp_bruteforce", "old_check"}, page.Items[idx(local)].Checks)

	rec = doJSON(t, r, http.MethodGet, "/security/attackers?since=soon", token, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSecurityVerdicts_ListsByNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, token, _ := setupSecurityRouter(t, &csmAgent{})
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)
	csm := repo.NewCSMRepo(db, nil)
	require.NoError(t, csm.InsertVerdict(t.Context(), &models.CSMVerdict{
		NodeID: nodeID, IP: "203.0.113.30", Reason: "mail_bruteforce", Verdict: "block",
		Nonce: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Payload: json.RawMessage(`{}`),
	}))
	require.NoError(t, csm.InsertVerdict(t.Context(), &models.CSMVerdict{
		NodeID: nodeID, IP: "198.51.100.7", Reason: "ssh_bruteforce", Verdict: "allow",
		Note: "address of fleet node node-7", Nonce: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Payload: json.RawMessage(`{}`),
	}))

	rec := doJSON(t, r, http.MethodGet, "/security/verdicts?node_id="+nodeID.String(), token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page struct {
		Items []struct {
			NodeID       string `json:"node_id"`
			NodeHostname string `json:"node_hostname"`
			IP           string `json:"ip"`
			Reason       string `json:"reason"`
			Verdict      string `json:"verdict"`
			Note         string `json:"note"`
			Nonce        string `json:"nonce"`
			CreatedAt    string `json:"created_at"`
		} `json:"items"`
		Total int `json:"total"`
	}
	decodeData(t, rec.Body.Bytes(), &page)
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "allow", page.Items[0].Verdict, "newest first")
	assert.Equal(t, "198.51.100.7", page.Items[0].IP)
	assert.Equal(t, "address of fleet node node-7", page.Items[0].Note)
	assert.NotEmpty(t, page.Items[0].NodeHostname)
	assert.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", page.Items[1].Nonce)

	rec = doJSON(t, r, http.MethodGet, "/security/verdicts?node_id="+nodeID.String()+"&limit=1", token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	decodeData(t, rec.Body.Bytes(), &page)
	assert.Equal(t, 2, page.Total)
	assert.Len(t, page.Items, 1)
}

type csmBlockJSON struct {
	Address   string     `json:"address"`
	Subnet    bool       `json:"subnet"`
	Reason    string     `json:"reason"`
	Source    string     `json:"source"`
	BlockedAt *time.Time `json:"blocked_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func testBlocks() []*agentv1.CSMBlock {
	blocked := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	return []*agentv1.CSMBlock{
		{Address: "203.0.113.7", Reason: "ssh_bruteforce", Source: "auto_response",
			BlockedAt: timestamppb.New(blocked), ExpiresAt: timestamppb.New(blocked.Add(time.Hour))},
		{Address: "203.0.113.0/24", Subnet: true, Reason: "mail_subnet_spray", BlockedAt: timestamppb.New(blocked)},
	}
}

func TestNodeCSMBlocks_ProxiesTheAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &csmAgent{blocks: testBlocks(), firewall: true}
	r, db, token, _ := setupSecurityRouter(t, agent)
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)

	rec := doJSON(t, r, http.MethodGet, "/nodes/"+nodeID.String()+"/csm/blocks", token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var list struct {
		FirewallEnabled bool           `json:"firewall_enabled"`
		Blocks          []csmBlockJSON `json:"blocks"`
	}
	decodeData(t, rec.Body.Bytes(), &list)
	assert.True(t, list.FirewallEnabled)
	require.Len(t, list.Blocks, 2)
	assert.Equal(t, "203.0.113.7", list.Blocks[0].Address)
	assert.Equal(t, "auto_response", list.Blocks[0].Source)
	require.NotNil(t, list.Blocks[0].ExpiresAt)
	assert.Equal(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC), list.Blocks[0].ExpiresAt.UTC())
	assert.True(t, list.Blocks[1].Subnet)
	assert.Nil(t, list.Blocks[1].ExpiresAt, "a permanent block has no expiry")
	require.NotNil(t, list.Blocks[1].BlockedAt)

	rec = doJSON(t, r, http.MethodGet, "/nodes/"+nodeID.String()+"/csm/blocks/check?ip=::ffff:203.0.113.7", token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var check struct {
		IP       string         `json:"ip"`
		Covering []csmBlockJSON `json:"covering"`
	}
	decodeData(t, rec.Body.Bytes(), &check)
	assert.Equal(t, "203.0.113.7", agent.gotIP, "the agent gets the canonical address")
	assert.Equal(t, "203.0.113.7", check.IP)
	assert.Len(t, check.Covering, 2)

	agent.gotIP = ""
	for _, query := range []string{"", "?ip=", "?ip=203.0.113.0/24", "?ip=nope"} {
		rec = doJSON(t, r, http.MethodGet, "/nodes/"+nodeID.String()+"/csm/blocks/check"+query, token, nil)
		assert.Equal(t, http.StatusBadRequest, rec.Code, query)
		assert.Equal(t, "invalid_ip", errorCode(t, rec), query)
	}
	assert.Empty(t, agent.gotIP, "a bad address never reaches the node")
}

// Lifting a block is an operator action on a node's firewall, so it is
// audited with who did it, where, and what came off.
func TestNodeCSMUnban_AuditsTheRemovedBlocks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &csmAgent{blocks: testBlocks()}
	r, db, token, audit := setupSecurityRouter(t, agent)
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)
	ip := testAttacker()
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_id = $1`, ip) })

	rec := doJSON(t, r, http.MethodPost, "/nodes/"+nodeID.String()+"/csm/unban", token, map[string]string{"ip": ip})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		IP      string         `json:"ip"`
		Removed []csmBlockJSON `json:"removed"`
	}
	decodeData(t, rec.Body.Bytes(), &out)
	assert.Equal(t, ip, agent.gotIP)
	assert.Equal(t, ip, out.IP)
	require.Len(t, out.Removed, 2)

	audit.Flush()
	var (
		action, resourceType string
		userID               uuid.NullUUID
		details              []byte
	)
	require.NoError(t, db.QueryRow(`SELECT action, resource_type, user_id, details FROM audit_logs
		WHERE resource_id = $1 ORDER BY created_at DESC LIMIT 1`, ip).Scan(&action, &resourceType, &userID, &details))
	assert.Equal(t, models.AuditDelete, action)
	assert.Equal(t, "csm_block", resourceType)
	assert.True(t, userID.Valid)
	var d struct {
		NodeID  string   `json:"node_id"`
		IP      string   `json:"ip"`
		Removed []string `json:"removed"`
	}
	require.NoError(t, json.Unmarshal(details, &d))
	assert.Equal(t, nodeID.String(), d.NodeID)
	assert.Equal(t, ip, d.IP)
	assert.Equal(t, []string{"203.0.113.7", "203.0.113.0/24"}, d.Removed)

	for _, body := range []any{map[string]string{"ip": "nope"}, map[string]string{}, "not an object"} {
		rec = doJSON(t, r, http.MethodPost, "/nodes/"+nodeID.String()+"/csm/unban", token, body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
	}
}

func TestNodeCSM_MapsAgentErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &csmAgent{}
	r, db, token, _ := setupSecurityRouter(t, agent)
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)

	for _, c := range []struct {
		err  error
		code int
		want string
	}{
		{status.Error(codes.FailedPrecondition, "csm is not enabled"), http.StatusConflict, "csm_not_enabled"},
		{status.Error(codes.Unavailable, "csm api unreachable"), http.StatusServiceUnavailable, "csm_unavailable"},
		{status.Error(codes.InvalidArgument, "bad ip"), http.StatusBadRequest, "invalid_argument"},
		{status.Error(codes.Internal, "boom"), http.StatusBadGateway, "csm_rpc_failed"},
	} {
		agent.err = c.err
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, "/nodes/" + nodeID.String() + "/csm/blocks"},
			{http.MethodGet, "/nodes/" + nodeID.String() + "/csm/blocks/check?ip=203.0.113.7"},
			{http.MethodPost, "/nodes/" + nodeID.String() + "/csm/unban"},
		} {
			rec := doJSON(t, r, req.method, req.path, token, map[string]string{"ip": "203.0.113.7"})
			assert.Equal(t, c.code, rec.Code, "%s %s: %s", req.method, req.path, c.err)
			assert.Equal(t, c.want, errorCode(t, rec), req.path)
		}
	}

	for _, path := range []string{"/nodes/" + uuid.NewString() + "/csm/blocks", "/nodes/nope/csm/blocks"} {
		rec := doJSON(t, r, http.MethodGet, path, token, nil)
		assert.Contains(t, []int{http.StatusNotFound, http.StatusBadRequest}, rec.Code, path)
	}
	rec := doJSON(t, r, http.MethodGet, "/nodes/"+uuid.NewString()+"/csm/blocks", token, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "node_not_found", errorCode(t, rec))
}

// Every security route is owner-only, like the rest of /api/admin.
func TestSecurityRoutes_RejectNonOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, _, _ := setupSecurityRouter(t, &csmAgent{})
	nodeID, cleanup := seedFleetNode(t, db, nil)
	t.Cleanup(cleanup)
	userRepo := repo.NewUserRepo(db)
	suffix := uuid.NewString()[:8]
	hash, err := auth.HashPassword("testpass")
	require.NoError(t, err)
	user := &models.User{
		Email: "sec-acct-" + suffix + "@test.local", Username: "sec-acct-" + suffix,
		PasswordHash: hash, Role: models.RoleAccount, DisplayName: "Account", Status: models.StatusActive,
	}
	require.NoError(t, userRepo.Create(t.Context(), user))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, user.ID) })
	token, err := auth.GenerateAccessToken("test-secret", 15*time.Minute, user.ID, user.Email, user.Username, string(user.Role), 0)
	require.NoError(t, err)

	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/security/findings"},
		{http.MethodGet, "/security/attackers"},
		{http.MethodGet, "/security/verdicts"},
		{http.MethodGet, "/nodes/" + nodeID.String() + "/csm/blocks"},
		{http.MethodGet, "/nodes/" + nodeID.String() + "/csm/blocks/check?ip=203.0.113.7"},
		{http.MethodPost, "/nodes/" + nodeID.String() + "/csm/unban"},
	} {
		rec := doJSON(t, r, req.method, req.path, token, map[string]string{"ip": "203.0.113.7"})
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s %s", req.method, req.path)
	}
}
