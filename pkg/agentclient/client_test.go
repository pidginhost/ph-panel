package agentclient_test

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func TestDial_RejectsEmptyEndpoint(t *testing.T) {
	if _, err := agentclient.Dial("", agentclient.DialOptions{Insecure: true}); err == nil {
		t.Fatal("empty endpoint must be rejected")
	}
}

func TestDial_RejectsNeitherInsecureNorTLS(t *testing.T) {
	_, err := agentclient.Dial("host:1234", agentclient.DialOptions{})
	if err == nil {
		t.Fatal("dial with neither Insecure nor TLSConfig must be rejected")
	}
	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("expected 'exactly one' guidance in error, got %v", err)
	}
}

func TestDial_RejectsBothInsecureAndTLS(t *testing.T) {
	_, err := agentclient.Dial("host:1234", agentclient.DialOptions{
		Insecure:  true,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13},
	})
	if err == nil {
		t.Fatal("dial with both Insecure=true AND a TLSConfig must be rejected")
	}
	if !strings.Contains(err.Error(), "conflicts") {
		t.Errorf("expected 'conflicts' in error, got %v", err)
	}
}

func TestDial_TLSConfig_Accepted(t *testing.T) {
	c, err := agentclient.Dial("host:1234", agentclient.DialOptions{
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13},
	})
	if err != nil {
		t.Fatalf("dial with TLSConfig should succeed (lazy connect): %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestDial_StripsSchemeFromEndpoint(t *testing.T) {
	// Proxies to the underlying grpc.NewClient — if the scheme isn't
	// stripped, grpc parses it as the resolver name and produces a
	// different target. We indirectly assert correct handling by
	// dialing successfully (the connection is lazy, so no round-trip
	// is required) and seeing Close() return without error.
	for _, endpoint := range []string{
		"host.example.com:8443",
		"https://host.example.com:8443",
		"grpc://host.example.com:8443",
	} {
		c, err := agentclient.Dial(endpoint, agentclient.DialOptions{Insecure: true})
		if err != nil {
			t.Fatalf("dial %q: %v", endpoint, err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("close %q: %v", endpoint, err)
		}
	}
}

// stubProvisioning is a minimal ProvisioningServiceServer that
// records each call so tests can assert the client reached the
// server with the right payload.
type stubProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer
	listCalls   atomic.Int64
	applyCalls  atomic.Int64
	syncCalls   atomic.Int64
	lastApplyID string
}

func (s *stubProvisioning) ListResources(_ context.Context, _ *agentv1.ListResourcesRequest) (*agentv1.ListResourcesResponse, error) {
	s.listCalls.Add(1)
	return &agentv1.ListResourcesResponse{
		Resources: []*agentv1.ResourceRef{
			{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
			{TenantId: "t1", ResourceType: "domain", ResourceId: "example.com"},
		},
	}, nil
}

func (s *stubProvisioning) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.applyCalls.Add(1)
	s.lastApplyID = req.OperationId
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

func (s *stubProvisioning) SyncState(_ context.Context, _ *agentv1.DesiredState) (*agentv1.SyncResult, error) {
	s.syncCalls.Add(1)
	return &agentv1.SyncResult{Success: true}, nil
}

// startBufconnAgent stands up a bufconn-backed stub agent and
// returns a Client wired to it. Used by the round-trip tests.
func startBufconnAgent(t *testing.T) (*agentclient.Client, *stubProvisioning) {
	t.Helper()

	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	stub := &stubProvisioning{}
	agentv1.RegisterProvisioningServiceServer(srv, stub)

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = srv.Serve(lis)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial bufconn: %v", err)
	}

	client := agentclient.NewClientFromConn(conn)
	t.Cleanup(func() {
		_ = conn.Close()
		srv.GracefulStop()
		<-serverDone
	})
	return client, stub
}

func TestListResources_RoundTrips(t *testing.T) {
	client, stub := startBufconnAgent(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := client.ListResources(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if stub.listCalls.Load() != 1 {
		t.Errorf("server call count: want 1, got %d", stub.listCalls.Load())
	}
	if len(resp.Resources) != 2 {
		t.Errorf("response size: want 2, got %d", len(resp.Resources))
	}
}

func TestApplyChange_PassesOperationIDThrough(t *testing.T) {
	client, stub := startBufconnAgent(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := client.ApplyChange(ctx, &agentv1.ChangeRequest{
		TenantId:    "t1",
		Type:        agentv1.ChangeType_CREATE,
		OperationId: "op-12345",
		Change: &agentv1.ChangeRequest_Domain{
			Domain: &agentv1.Domain{Name: "example.com"},
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if stub.lastApplyID != "op-12345" {
		t.Errorf("operation_id not propagated: want op-12345, got %q", stub.lastApplyID)
	}
}

func TestSyncState_RoundTrips(t *testing.T) {
	client, stub := startBufconnAgent(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := client.SyncState(ctx, &agentv1.DesiredState{NodeId: "node-1"})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stub.syncCalls.Load() != 1 {
		t.Errorf("server call count: want 1, got %d", stub.syncCalls.Load())
	}
}

func TestClient_CloseIsIdempotent(t *testing.T) {
	c, err := agentclient.Dial("127.0.0.1:0", agentclient.DialOptions{Insecure: true})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second close: %v (must be safe/no-op)", err)
	}
}

// TestServiceAccessorsAreWired guards the failure mode a compile cannot catch:
// the Client has two constructors, and a service added to one but not the
// other yields a nil client that panics on first use rather than at build
// time. NewClientFromConn is the one tests and pooled callers take.
func TestServiceAccessorsAreWired(t *testing.T) {
	client, _ := startBufconnAgent(t)

	if client.Migration() == nil {
		t.Fatal("Migration() is nil: MigrationService is not wired into NewClientFromConn")
	}
	if client.Mail() == nil {
		t.Fatal("Mail() is nil")
	}
	if client.DNS() == nil {
		t.Fatal("DNS() is nil")
	}
	if client.Logs() == nil {
		t.Fatal("Logs() is nil")
	}
	if client.WebmailImport() == nil {
		t.Fatal("WebmailImport() is nil")
	}
	if client.CSM() == nil {
		t.Fatal("CSM() is nil")
	}
}

// stubSites answers GetSite with the domain it was asked about.
type stubSites struct {
	agentv1.UnimplementedSiteServiceServer
}

func (stubSites) GetSite(_ context.Context, req *agentv1.GetSiteRequest) (*agentv1.GetSiteResponse, error) {
	return &agentv1.GetSiteResponse{Warning: req.GetTenantId() + "/" + req.GetDomain()}, nil
}

// Sites must reach the agent's SiteService through either constructor.
func TestSites_RoundTrips(t *testing.T) {
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterSiteServiceServer(srv, stubSites{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-serverDone
	})
	bufDialer := grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	})

	conn, err := grpc.NewClient("passthrough:///bufnet", bufDialer,
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial bufconn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	dialed, err := agentclient.Dial("passthrough:///bufnet", agentclient.DialOptions{
		Insecure: true,
		Extra:    []grpc.DialOption{bufDialer},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = dialed.Close() })

	for name, client := range map[string]*agentclient.Client{
		"NewClientFromConn": agentclient.NewClientFromConn(conn),
		"Dial":              dialed,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			resp, err := client.Sites().GetSite(ctx, &agentv1.GetSiteRequest{TenantId: "t1", Domain: "example.com"})
			if err != nil {
				t.Fatalf("get site: %v", err)
			}
			if resp.GetWarning() != "t1/example.com" {
				t.Errorf("request did not reach the SiteService: got %q", resp.GetWarning())
			}
		})
	}
}
