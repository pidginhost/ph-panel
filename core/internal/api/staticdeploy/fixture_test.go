package staticdeploy_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// siteNode is a node's SiteService with the staging rules of the agent: a
// stream without a slot opens one, a slot belongs to its tenant, a chunk
// may not start past the end of what the slot holds, and a repeated
// offset overwrites.
type siteNode struct {
	agentv1.UnimplementedSiteServiceServer

	mu    sync.Mutex
	slots map[string]*stagedSlot
	next  int
	// gate, when set, holds each upload after its first chunk until it is
	// closed; entered reports that an upload is held.
	gate    chan struct{}
	entered chan struct{}
	// down fails every call, as a node that does not answer.
	down bool
	// uploads counts the upload streams the node was sent.
	uploads int
}

type stagedSlot struct {
	tenant string
	data   []byte
}

func newSiteNode() *siteNode { return &siteNode{slots: map[string]*stagedSlot{}} }

func (n *siteNode) UploadArchive(stream agentv1.SiteService_UploadArchiveServer) error {
	n.mu.Lock()
	n.uploads++
	n.mu.Unlock()
	var id string
	for first := true; ; first = false {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if first {
			if id, err = n.open(req); err != nil {
				return err
			}
			if gate := n.held(); gate != nil {
				n.entered <- struct{}{}
				<-gate
			}
		}
		if err := n.write(id, req.GetOffset(), req.GetData()); err != nil {
			return err
		}
	}
	n.mu.Lock()
	size := len(n.slots[id].data)
	n.mu.Unlock()
	return stream.SendAndClose(&agentv1.UploadSiteArchiveResponse{StagingId: id, BytesWritten: uint64(size)})
}

func (n *siteNode) open(req *agentv1.UploadSiteArchiveRequest) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return "", status.Error(codes.Unavailable, "node down")
	}
	id := req.GetStagingId()
	if id == "" {
		n.next++
		id = fmt.Sprintf("slot-%d", n.next)
		n.slots[id] = &stagedSlot{tenant: req.GetTenantId()}
	}
	slot, ok := n.slots[id]
	if !ok {
		return "", status.Errorf(codes.NotFound, "unknown staging id %q", id)
	}
	if slot.tenant != req.GetTenantId() {
		return "", status.Error(codes.PermissionDenied, "slot of another tenant")
	}
	return id, nil
}

func (n *siteNode) uploadCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.uploads
}

func (n *siteNode) held() chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.gate
}

func (n *siteNode) write(id string, offset uint64, data []byte) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	slot, ok := n.slots[id]
	if !ok {
		return status.Errorf(codes.NotFound, "unknown staging id %q", id)
	}
	if offset > uint64(len(slot.data)) {
		return status.Errorf(codes.InvalidArgument, "offset %d is past the end of a %d byte archive", offset, len(slot.data))
	}
	if end := int(offset) + len(data); end > len(slot.data) {
		slot.data = append(slot.data, make([]byte, end-len(slot.data))...)
	}
	copy(slot.data[offset:], data)
	return nil
}

func (n *siteNode) GetUploadStatus(_ context.Context, req *agentv1.GetSiteUploadStatusRequest) (*agentv1.GetSiteUploadStatusResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return nil, status.Error(codes.Unavailable, "node down")
	}
	slot, ok := n.slots[req.GetStagingId()]
	if !ok || slot.tenant != req.GetTenantId() {
		return &agentv1.GetSiteUploadStatusResponse{}, nil
	}
	return &agentv1.GetSiteUploadStatusResponse{Found: true, Bytes: uint64(len(slot.data))}, nil
}

// archive is what the node holds in slot.
func (n *siteNode) archive(slot string) []byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s, ok := n.slots[slot]; ok {
		return append([]byte(nil), s.data...)
	}
	return nil
}

func (n *siteNode) set(fn func(n *siteNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	fn(n)
}

// serve starts n over bufconn and returns a dialer that reaches it.
func (n *siteNode) serve(t *testing.T) staticsite.SiteDialer {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	agentv1.RegisterSiteServiceServer(srv, n)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		conn, err := grpc.NewClient("passthrough:///site-node",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, nil, err
		}
		return agentv1.NewSiteServiceClient(conn), conn.Close, nil
	}
}

type fixture struct {
	db        *sql.DB
	router    *chi.Mux
	deploys   *staticsite.Deploys
	audit     *service.AuditLogger
	node      *siteNode
	userID    uuid.UUID
	accountID uuid.UUID
	nodeID    uuid.UUID
	domain    models.Domain
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", url)
	require.NoError(t, err)
	if err := db.Ping(); err != nil {
		t.Skipf("database unavailable: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// setup places a fresh account with static hosting turned on for its
// first domain on a node that serves static sites, behind the ticket
// routes.
func setup(t *testing.T) *fixture {
	t.Helper()
	db := openTestDB(t)
	ctx := t.Context()
	suffix := uuid.NewString()[:8]

	hash, err := auth.HashPassword("testpass")
	require.NoError(t, err)
	owner := &models.User{
		Email: "sd-owner-" + suffix + "@test.local", Username: "sd-owner-" + suffix, PasswordHash: hash,
		Role: models.RoleOwner, DisplayName: "Owner", Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, owner))
	node := &models.Node{
		Name: "sd-node-" + suffix, Hostname: "sd-node.test", IPAddress: "127.0.0.1", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusActive, MaxAccounts: 100, AgentURL: "bufnet", AgentToken: "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{
		NodeID: node.ID, ReceivedAt: time.Now().UTC(), Capabilities: []string{models.StaticSitesCapability},
	}))
	acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{
		Username: "sd-" + suffix, Email: "sd-" + suffix + "@test.local", Password: "testpass",
		ResellerID: owner.ID, NodeID: &node.ID, MainDomain: "sd-" + suffix + ".example.test",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.WithoutCancel(ctx)
		_, _ = db.ExecContext(bg, `DELETE FROM accounts WHERE id=$1`, acct.ID)
		_, _ = db.ExecContext(bg, `DELETE FROM users WHERE id IN ($1, $2)`, user.ID, owner.ID)
		_, _ = db.ExecContext(bg, `DELETE FROM nodes WHERE id=$1`, node.ID)
	})
	domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(ctx, &models.StaticSite{DomainID: domains[0].ID, SPAMode: models.StaticSPAModeAuto}))

	f := &fixture{
		db: db, node: newSiteNode(), audit: service.NewAuditLogger(db),
		userID: user.ID, accountID: acct.ID, nodeID: node.ID, domain: domains[0],
	}
	f.deploys = staticsite.NewDeploys(db, f.node.serve(t), 30*time.Second)
	f.router = chi.NewRouter()
	f.router.Route("/api/static-deploys", staticdeploy.NewHandler(f.deploys, f.audit).Routes)
	return f
}

// open opens a deploy as the account's session does and returns it with
// its ticket.
func (f *fixture) open(t *testing.T) (*models.StaticDeploy, string) {
	t.Helper()
	return f.openWith(t, staticsite.OpenInput{Domain: &f.domain, Source: models.StaticDeploySourceSession, CreatedBy: f.userID})
}

func (f *fixture) openWith(t *testing.T, in staticsite.OpenInput) (*models.StaticDeploy, string) {
	t.Helper()
	d, ticket, err := f.deploys.Open(t.Context(), in)
	require.NoError(t, err)
	return d, ticket
}

func (f *fixture) do(t *testing.T, method, path, ticket string, body []byte, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	if ticket != "" {
		req.Header.Set("Authorization", "Bearer "+ticket)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func deployPath(id uuid.UUID) string { return "/api/static-deploys/" + id.String() }

// put sends data as the slice of a total byte archive starting at start.
func (f *fixture) put(t *testing.T, id uuid.UUID, ticket string, start, total int64, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	header := http.Header{}
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+int64(len(data))-1, total))
	return f.do(t, http.MethodPut, deployPath(id)+"/archive", ticket, data, header)
}

func (f *fixture) get(t *testing.T, id uuid.UUID, ticket string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, deployPath(id), ticket, nil, nil)
}

func (f *fixture) finish(t *testing.T, id uuid.UUID, ticket, sum string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"sha256": sum})
	require.NoError(t, err)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	return f.do(t, http.MethodPost, deployPath(id)+"/finish", ticket, body, header)
}

func (f *fixture) stored(t *testing.T, id uuid.UUID) *models.StaticDeploy {
	t.Helper()
	d, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func hexSum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func requireError(t *testing.T, rec *httptest.ResponseRecorder, code int, errCode string) {
	t.Helper()
	require.Equal(t, code, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"`+errCode+`"}`, rec.Body.String())
}

func decodeState(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var env struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	return env.Data
}
