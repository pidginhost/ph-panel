package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/dbclusterhealth"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

type fakeMemberLister struct {
	members []models.DbClusterMember
	err     error
}

func (f *fakeMemberLister) ListMembers(_ context.Context, _ uuid.UUID) ([]models.DbClusterMember, error) {
	return f.members, f.err
}

type fakePatroni struct {
	// byURL maps a member rest_url to its poll result.
	byURL map[string][]dbclusterhealth.MemberStatus
	errs  map[string]error
}

func (f *fakePatroni) Poll(_ context.Context, restURL string) ([]dbclusterhealth.MemberStatus, error) {
	if err := f.errs[restURL]; err != nil {
		return nil, err
	}
	return f.byURL[restURL], nil
}

func TestLeaderNodeID_ResolvesLiveLeader(t *testing.T) {
	leaderNode := uuid.New()
	replicaNode := uuid.New()
	lister := &fakeMemberLister{members: []models.DbClusterMember{
		{NodeID: replicaNode, PatroniName: "pg-2", RestURL: "http://r2:8008"},
		{NodeID: leaderNode, PatroniName: "pg-1", RestURL: "http://r1:8008"},
	}}
	patroni := &fakePatroni{byURL: map[string][]dbclusterhealth.MemberStatus{
		"http://r2:8008": {
			{Name: "pg-1", Role: "leader"},
			{Name: "pg-2", Role: "replica"},
		},
	}}
	dp := NewDbClusterMigrationDataPlane(nil, lister, patroni, nil)

	got, err := dp.leaderNodeID(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("leaderNodeID: %v", err)
	}
	if got != leaderNode {
		t.Fatalf("got %s, want leader %s", got, leaderNode)
	}
}

func TestLeaderNodeID_FallsBackWhenFirstMemberUnreachable(t *testing.T) {
	leaderNode := uuid.New()
	lister := &fakeMemberLister{members: []models.DbClusterMember{
		{NodeID: uuid.New(), PatroniName: "pg-1", RestURL: "http://dead:8008"},
		{NodeID: leaderNode, PatroniName: "pg-2", RestURL: "http://live:8008"},
	}}
	patroni := &fakePatroni{
		errs:  map[string]error{"http://dead:8008": errors.New("connection refused")},
		byURL: map[string][]dbclusterhealth.MemberStatus{"http://live:8008": {{Name: "pg-2", Role: "leader"}}},
	}
	dp := NewDbClusterMigrationDataPlane(nil, lister, patroni, nil)

	got, err := dp.leaderNodeID(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("leaderNodeID: %v", err)
	}
	if got != leaderNode {
		t.Fatalf("got %s, want %s", got, leaderNode)
	}
}

func TestLeaderNodeID_Errors(t *testing.T) {
	clusterID := uuid.New()
	cases := []struct {
		name    string
		lister  *fakeMemberLister
		patroni *fakePatroni
		wantSub string
	}{
		{
			name:    "no members",
			lister:  &fakeMemberLister{},
			patroni: &fakePatroni{},
			wantSub: "no members",
		},
		{
			name:   "no member answered",
			lister: &fakeMemberLister{members: []models.DbClusterMember{{PatroniName: "pg-1", RestURL: "http://dead:8008"}}},
			patroni: &fakePatroni{errs: map[string]error{
				"http://dead:8008": errors.New("refused"),
			}},
			wantSub: "answered Patroni",
		},
		{
			name:   "no leader in cluster",
			lister: &fakeMemberLister{members: []models.DbClusterMember{{PatroniName: "pg-1", RestURL: "http://r1:8008"}}},
			patroni: &fakePatroni{byURL: map[string][]dbclusterhealth.MemberStatus{
				"http://r1:8008": {{Name: "pg-1", Role: "replica"}},
			}},
			wantSub: "no leader",
		},
		{
			name:   "leader not a known member",
			lister: &fakeMemberLister{members: []models.DbClusterMember{{PatroniName: "pg-1", RestURL: "http://r1:8008"}}},
			patroni: &fakePatroni{byURL: map[string][]dbclusterhealth.MemberStatus{
				"http://r1:8008": {{Name: "pg-ghost", Role: "leader"}},
			}},
			wantSub: "not a known member",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dp := NewDbClusterMigrationDataPlane(nil, tc.lister, tc.patroni, nil)
			_, err := dp.leaderNodeID(context.Background(), clusterID)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

type recordingMigrationDatabaseServer struct {
	agentv1.UnimplementedDatabaseServiceServer

	mu        sync.Mutex
	createReq *agentv1.CreateMigratedDatabaseRequest
	importReq []*agentv1.ImportMigratedDatabaseRequest
	importRes *agentv1.ImportMigratedDatabaseResponse
	export    [][]byte
	tables    []*agentv1.DatabaseTable
	execute   func(*agentv1.ExecuteSQLRequest) (*agentv1.ExecuteSQLResponse, error)
	credResp  *agentv1.ExportDatabaseCredentialResponse
}

func (s *recordingMigrationDatabaseServer) CreateMigratedDatabase(_ context.Context, req *agentv1.CreateMigratedDatabaseRequest) (*agentv1.CreateMigratedDatabaseResponse, error) {
	s.mu.Lock()
	s.createReq = req
	s.mu.Unlock()
	return &agentv1.CreateMigratedDatabaseResponse{Created: true}, nil
}

func (s *recordingMigrationDatabaseServer) ImportMigratedDatabase(stream grpc.ClientStreamingServer[agentv1.ImportMigratedDatabaseRequest, agentv1.ImportMigratedDatabaseResponse]) error {
	var bytesImported int64
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.importReq = append(s.importReq, req)
		s.mu.Unlock()
		bytesImported += int64(len(req.GetChunk()))
	}
	resp := s.importRes
	if resp == nil {
		resp = &agentv1.ImportMigratedDatabaseResponse{
			Success:       true,
			BytesImported: bytesImported,
		}
	}
	return stream.SendAndClose(resp)
}

func (s *recordingMigrationDatabaseServer) ExportDatabaseStream(_ *agentv1.ExportDatabaseStreamRequest, stream grpc.ServerStreamingServer[agentv1.ExportDatabaseChunk]) error {
	for _, chunk := range s.export {
		if err := stream.Send(&agentv1.ExportDatabaseChunk{Data: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (s *recordingMigrationDatabaseServer) ExportDatabaseCredential(context.Context, *agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error) {
	if s.credResp != nil {
		return s.credResp, nil
	}
	return &agentv1.ExportDatabaseCredentialResponse{
		Username:         "source_user",
		Engine:           models.DbClusterEnginePostgreSQL,
		SealedCredential: []byte("sealed-password"),
	}, nil
}

func (s *recordingMigrationDatabaseServer) ListTables(context.Context, *agentv1.ListTablesRequest) (*agentv1.ListTablesResponse, error) {
	return &agentv1.ListTablesResponse{Tables: s.tables}, nil
}

func (s *recordingMigrationDatabaseServer) ExecuteSQL(_ context.Context, req *agentv1.ExecuteSQLRequest) (*agentv1.ExecuteSQLResponse, error) {
	if s.execute != nil {
		return s.execute(req)
	}
	return sqlCountResponse(0), nil
}

func (s *recordingMigrationDatabaseServer) lastCreateReq() *agentv1.CreateMigratedDatabaseRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createReq
}

func (s *recordingMigrationDatabaseServer) importRequests() []*agentv1.ImportMigratedDatabaseRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*agentv1.ImportMigratedDatabaseRequest(nil), s.importReq...)
}

func sqlCountResponse(count int64) *agentv1.ExecuteSQLResponse {
	return &agentv1.ExecuteSQLResponse{
		Columns: []string{"count"},
		Rows: []*agentv1.SQLRow{{
			Values: []*agentv1.SQLValue{{Value: fmt.Sprint(count)}},
		}},
	}
}

type migrationBufconnDialer struct {
	dial func() (*grpc.ClientConn, error)
}

func (d *migrationBufconnDialer) FilesClient(context.Context, uuid.UUID) (*FilesClient, error) {
	if d.dial == nil {
		return nil, errors.New("unexpected agent dial")
	}
	conn, err := d.dial()
	if err != nil {
		return nil, err
	}
	return &FilesClient{Client: agentclient.NewClientFromConn(conn)}, nil
}

func startMigrationDatabaseAgent(t *testing.T, stub agentv1.DatabaseServiceServer) *migrationBufconnDialer {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	agentv1.RegisterDatabaseServiceServer(srv, stub)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})
	return &migrationBufconnDialer{
		dial: func() (*grpc.ClientConn, error) {
			return grpc.NewClient(
				"passthrough:///bufnet",
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return lis.DialContext(ctx)
				}),
				grpc.WithTransportCredentials(insecure.NewCredentials()),
			)
		},
	}
}

func migrationDataPlaneForAgent(t *testing.T, stub *recordingMigrationDatabaseServer) (*DbClusterMigrationDataPlane, uuid.UUID) {
	t.Helper()
	leaderNodeID := uuid.New()
	lister := &fakeMemberLister{members: []models.DbClusterMember{
		{NodeID: leaderNodeID, PatroniName: "pg-1", RestURL: "http://pg-1:8008"},
	}}
	patroni := &fakePatroni{byURL: map[string][]dbclusterhealth.MemberStatus{
		"http://pg-1:8008": {{Name: "pg-1", Role: "leader"}},
	}}
	dp := NewDbClusterMigrationDataPlane(startMigrationDatabaseAgent(t, stub), lister, patroni, nil)
	return dp, uuid.New()
}

func TestCreateOnClusterUsesRelayedCredentialUsername(t *testing.T) {
	stub := &recordingMigrationDatabaseServer{}
	dp, clusterID := migrationDataPlaneForAgent(t, stub)
	accountID := uuid.New()
	cred := SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      bytes.Repeat([]byte("k"), 32),
	}

	err := dp.CreateOnCluster(context.Background(), &models.DbCluster{ID: clusterID}, &models.Database{
		AccountID: accountID,
		Name:      "pg_app",
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  "panel_cached_user",
	}, cred)
	if err != nil {
		t.Fatalf("CreateOnCluster: %v", err)
	}

	req := stub.lastCreateReq()
	if req == nil {
		t.Fatal("CreateMigratedDatabase was not called")
	}
	if req.Username != cred.Username {
		t.Fatalf("create username = %q, want relayed username %q", req.Username, cred.Username)
	}
	if !bytes.Equal(req.SealedCredential, cred.Sealed) {
		t.Fatal("create did not relay sealed credential")
	}
	if !bytes.Equal(req.SealKey, cred.Key) {
		t.Fatal("create did not relay seal key")
	}
}

func TestCreateOnClusterRejectsMalformedCredentialBeforeDial(t *testing.T) {
	dp := NewDbClusterMigrationDataPlane(&migrationBufconnDialer{}, &fakeMemberLister{}, &fakePatroni{}, nil)
	err := dp.CreateOnCluster(context.Background(), &models.DbCluster{ID: uuid.New()}, &models.Database{Name: "pg_app"}, SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      []byte("short"),
	})
	if err == nil {
		t.Fatal("expected malformed credential error")
	}
	if !strings.Contains(err.Error(), "seal key must be 32 bytes") {
		t.Fatalf("error %q does not mention key size", err.Error())
	}
}

func TestExportDatabaseRejectsOversizedStream(t *testing.T) {
	sourceNodeID := uuid.New()
	stub := &recordingMigrationDatabaseServer{export: [][]byte{[]byte("abc"), []byte("def")}}
	dp, _ := migrationDataPlaneForAgent(t, stub)
	dp.dumpMaxBytes = 5

	_, err := dp.ExportDatabase(context.Background(), &models.Account{
		ID:     uuid.New(),
		NodeID: &sourceNodeID,
	}, &models.Database{Name: "pg_app"})
	if err == nil {
		t.Fatal("expected oversized dump error")
	}
	if !strings.Contains(err.Error(), "dump exceeded 5 bytes") {
		t.Fatalf("error %q does not mention dump limit", err.Error())
	}
}

func TestSealedCredentialRejectsNonPostgresCredentialEngine(t *testing.T) {
	sourceNodeID := uuid.New()
	stub := &recordingMigrationDatabaseServer{credResp: &agentv1.ExportDatabaseCredentialResponse{
		Username:         "source_user",
		Engine:           models.DbClusterEngineMariaDB,
		SealedCredential: []byte("sealed-password"),
	}}
	dp, _ := migrationDataPlaneForAgent(t, stub)
	dp.newKey = func() ([]byte, error) { return bytes.Repeat([]byte("k"), 32), nil }

	_, err := dp.SealedCredential(context.Background(), &models.Account{
		ID:     uuid.New(),
		NodeID: &sourceNodeID,
	}, &models.Database{Name: "pg_app", Engine: models.DbClusterEnginePostgreSQL})
	if err == nil {
		t.Fatal("expected credential engine error")
	}
	if !strings.Contains(err.Error(), "want postgresql") {
		t.Fatalf("error %q does not mention credential engine", err.Error())
	}
}

func TestImportToClusterSendsHeaderBeforeOneMiBChunks(t *testing.T) {
	stub := &recordingMigrationDatabaseServer{}
	dp, clusterID := migrationDataPlaneForAgent(t, stub)
	accountID := uuid.New()
	cred := SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      bytes.Repeat([]byte("k"), 32),
	}
	data := append(bytes.Repeat([]byte("a"), migrationImportChunkBytes), []byte("end")...)

	err := dp.ImportToCluster(context.Background(), &models.DbCluster{ID: clusterID}, &models.Database{
		AccountID: accountID,
		Name:      "pg_app",
		Engine:    models.DbClusterEnginePostgreSQL,
		Username:  "panel_cached_user",
	}, DBExportArtifact{Ref: "pg_app.sql", Bytes: int64(len(data)), Data: data}, cred)
	if err != nil {
		t.Fatalf("ImportToCluster: %v", err)
	}

	reqs := stub.importRequests()
	if len(reqs) != 3 {
		t.Fatalf("stream sent %d messages, want header plus 2 chunks", len(reqs))
	}
	header := reqs[0].GetHeader()
	if header == nil {
		t.Fatal("first stream message is not the header")
	}
	if header.Username != cred.Username {
		t.Fatalf("header username = %q, want %q", header.Username, cred.Username)
	}
	if !bytes.Equal(header.SealedCredential, cred.Sealed) {
		t.Fatal("header did not relay sealed credential")
	}
	if !bytes.Equal(header.SealKey, cred.Key) {
		t.Fatal("header did not relay seal key")
	}
	if got := len(reqs[1].GetChunk()); got != migrationImportChunkBytes {
		t.Fatalf("first chunk length = %d, want %d", got, migrationImportChunkBytes)
	}
	if got := string(reqs[2].GetChunk()); got != "end" {
		t.Fatalf("second chunk = %q, want %q", got, "end")
	}
}

func TestImportToClusterRejectsOversizedArtifactBeforeDial(t *testing.T) {
	dp := NewDbClusterMigrationDataPlane(&migrationBufconnDialer{}, &fakeMemberLister{}, &fakePatroni{}, nil)
	dp.dumpMaxBytes = 3
	err := dp.ImportToCluster(context.Background(), &models.DbCluster{ID: uuid.New()}, &models.Database{Name: "pg_app"}, DBExportArtifact{
		Ref:   "pg_app.sql",
		Bytes: 4,
		Data:  []byte("dump"),
	}, SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      bytes.Repeat([]byte("k"), 32),
	})
	if err == nil {
		t.Fatal("expected oversized dump error")
	}
	if !strings.Contains(err.Error(), "dump exceeded 3 bytes") {
		t.Fatalf("error %q does not mention dump limit", err.Error())
	}
}

func TestImportToClusterRejectsBadAgentResponse(t *testing.T) {
	cases := []struct {
		name    string
		resp    *agentv1.ImportMigratedDatabaseResponse
		wantSub string
	}{
		{
			name:    "unsuccessful",
			resp:    &agentv1.ImportMigratedDatabaseResponse{Success: false, BytesImported: 4},
			wantSub: "unsuccessful import",
		},
		{
			name:    "byte count mismatch",
			resp:    &agentv1.ImportMigratedDatabaseResponse{Success: true, BytesImported: 3},
			wantSub: "imported 3 bytes, want 4",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &recordingMigrationDatabaseServer{importRes: tc.resp}
			dp, clusterID := migrationDataPlaneForAgent(t, stub)
			err := dp.ImportToCluster(context.Background(), &models.DbCluster{ID: clusterID}, &models.Database{
				AccountID: uuid.New(),
				Name:      "pg_app",
				Engine:    models.DbClusterEnginePostgreSQL,
			}, DBExportArtifact{Ref: "pg_app.sql", Bytes: 4, Data: []byte("dump")}, SealedCredential{
				Username: "source_user",
				Sealed:   []byte("sealed-password"),
				Key:      bytes.Repeat([]byte("k"), 32),
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestCheckParityUsesExactSourceCountsAndCredentialVerifier(t *testing.T) {
	stub := &recordingMigrationDatabaseServer{
		tables: []*agentv1.DatabaseTable{
			{Name: "orders", RowCount: 999},
		},
		execute: func(req *agentv1.ExecuteSQLRequest) (*agentv1.ExecuteSQLResponse, error) {
			if strings.Contains(req.Sql, pq.QuoteIdentifier("orders")) {
				return sqlCountResponse(3), nil
			}
			return nil, fmt.Errorf("unexpected SQL %q", req.Sql)
		},
	}
	dp, clusterID := migrationDataPlaneForAgent(t, stub)
	accountID := uuid.New()
	sourceNodeID := uuid.New()
	cred := SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      bytes.Repeat([]byte("k"), 32),
	}

	err := dp.CheckParity(context.Background(), &models.Account{
		ID:     accountID,
		NodeID: &sourceNodeID,
	}, &models.DbCluster{ID: clusterID}, &models.Database{
		AccountID: accountID,
		Name:      "pg_app",
		Engine:    models.DbClusterEnginePostgreSQL,
	}, cred)
	if err != nil {
		t.Fatalf("CheckParity: %v", err)
	}

	reqs := stub.importRequests()
	if len(reqs) != 2 {
		t.Fatalf("target verifier stream sent %d messages, want header plus script", len(reqs))
	}
	header := reqs[0].GetHeader()
	if header == nil {
		t.Fatal("first target verifier message is not the header")
	}
	if header.Username != cred.Username {
		t.Fatalf("header username = %q, want %q", header.Username, cred.Username)
	}
	if !bytes.Equal(header.SealedCredential, cred.Sealed) {
		t.Fatal("target verifier did not relay sealed credential")
	}
	if !bytes.Equal(header.SealKey, cred.Key) {
		t.Fatal("target verifier did not relay seal key")
	}
	script := string(reqs[1].GetChunk())
	if !strings.Contains(script, "IF got <> 3") {
		t.Fatalf("target verifier script did not use exact source count: %s", script)
	}
	if strings.Contains(script, "999") {
		t.Fatalf("target verifier script used ListTables estimate instead of exact count: %s", script)
	}
	if !strings.Contains(script, "quote_ident('orders')") {
		t.Fatalf("target verifier script does not quote table name: %s", script)
	}
}

func TestCheckParityRejectsBadTargetVerifierResponse(t *testing.T) {
	stub := &recordingMigrationDatabaseServer{
		tables:    []*agentv1.DatabaseTable{{Name: "orders"}},
		importRes: &agentv1.ImportMigratedDatabaseResponse{Success: false},
		execute: func(req *agentv1.ExecuteSQLRequest) (*agentv1.ExecuteSQLResponse, error) {
			if strings.Contains(req.Sql, pq.QuoteIdentifier("orders")) {
				return sqlCountResponse(3), nil
			}
			return nil, fmt.Errorf("unexpected SQL %q", req.Sql)
		},
	}
	dp, clusterID := migrationDataPlaneForAgent(t, stub)
	accountID := uuid.New()
	sourceNodeID := uuid.New()

	err := dp.CheckParity(context.Background(), &models.Account{
		ID:     accountID,
		NodeID: &sourceNodeID,
	}, &models.DbCluster{ID: clusterID}, &models.Database{
		AccountID: accountID,
		Name:      "pg_app",
		Engine:    models.DbClusterEnginePostgreSQL,
	}, SealedCredential{
		Username: "source_user",
		Sealed:   []byte("sealed-password"),
		Key:      bytes.Repeat([]byte("k"), 32),
	})
	if err == nil {
		t.Fatal("expected target verifier error")
	}
	if !strings.Contains(err.Error(), "target verification was unsuccessful") {
		t.Fatalf("error %q does not mention target verifier response", err.Error())
	}
}
