package agentclient

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// quietAgent stays silent for quiet before it answers a backup, and records
// the connection each call arrived on.
type quietAgent struct {
	agentv1.UnimplementedProvisioningServiceServer
	quiet time.Duration

	mu    sync.Mutex
	conns map[string]string
}

func (a *quietAgent) record(ctx context.Context, call string) {
	p, _ := peer.FromContext(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conns[call] = p.Addr.String()
}

func (a *quietAgent) ListResources(ctx context.Context, _ *agentv1.ListResourcesRequest) (*agentv1.ListResourcesResponse, error) {
	a.record(ctx, "list")
	return &agentv1.ListResourcesResponse{}, nil
}

func (a *quietAgent) BackupTenant(ctx context.Context, _ *agentv1.BackupTenantRequest) (*agentv1.BackupTenantResult, error) {
	a.record(ctx, "backup")
	select {
	case <-time.After(a.quiet):
		return &agentv1.BackupTenantResult{Success: true}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// dialQuietAgent serves a over TCP with gRPC's default server options, which
// is how agents without a ping policy run.
func dialQuietAgent(t *testing.T, a *quietAgent) *Client {
	t.Helper()
	a.conns = map[string]string{}
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, a)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	client, err := Dial(lis.Addr().String(), DialOptions{Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// Only the long calls trade the fast ping away: gRPC servers count a ping as
// too early within five minutes of the last one, or within two hours on a
// connection without a call.
func TestLongCallsHaveTheirOwnConnection(t *testing.T) {
	if longCallKeepalive.Time <= 5*time.Minute || longCallKeepalive.PermitWithoutStream {
		t.Errorf("long calls ping too often for a default gRPC server: %+v", longCallKeepalive)
	}
	if defaultKeepalive.Time != 30*time.Second || tcpKeepalive.KeepAliveConfig.Idle != defaultKeepalive.Time {
		t.Error("a dead agent host must still be noticed within the default keepalive")
	}

	agent := &quietAgent{}
	client := dialQuietAgent(t, agent)
	if _, err := client.ListResources(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.BackupTenant(t.Context(), &agentv1.BackupTenantRequest{}); err != nil {
		t.Fatal(err)
	}
	if agent.conns["list"] == agent.conns["backup"] {
		t.Error("a backup shares the connection that pings every 30 seconds")
	}
}

func TestQuietBackupSurvivesDefaultServer(t *testing.T) {
	if testing.Short() {
		t.Skip("takes over two minutes")
	}
	client := dialQuietAgent(t, &quietAgent{quiet: 150 * time.Second})
	res, err := client.BackupTenant(t.Context(), &agentv1.BackupTenantRequest{})
	if err != nil {
		t.Fatalf("the quiet backup was cut (%s): %v", status.Code(err), err)
	}
	if !res.GetSuccess() {
		t.Error("backup did not report success")
	}
}

func TestClientClosePreservesBorrowedConnection(t *testing.T) {
	client := dialQuietAgent(t, &quietAgent{})
	borrowed := NewClientFromConn(client.Conn())
	if err := borrowed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.BackupTenant(t.Context(), &agentv1.BackupTenantRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestClientCloseConcurrent(t *testing.T) {
	client := dialQuietAgent(t, &quietAgent{})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := client.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestBulkCallsUseLongConnection(t *testing.T) {
	var calls []*grpc.ClientConn
	record := grpc.WithUnaryInterceptor(func(_ context.Context, _ string, _, _ any, conn *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		calls = append(calls, conn)
		return nil
	})
	client, err := Dial("localhost:9090", DialOptions{Insecure: true, Extra: []grpc.DialOption{record}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.SyncState(t.Context(), &agentv1.DesiredState{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.WebmailImport().PutContact(t.Context(), &agentv1.PutContactRequest{}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != client.longConn || calls[1] != client.longConn {
		t.Error("bulk sync and Webmail imports must both use the long connection")
	}
}
