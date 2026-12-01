package service_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// setAppsProvisioning is a ProvisioningService stub that records
// SetApps calls so tests can assert on the forwarded request payload.
type setAppsProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer

	mu          sync.Mutex
	setAppsReqs []*agentv1.SetAppsRequest
}

func (s *setAppsProvisioning) SetApps(_ context.Context, req *agentv1.SetAppsRequest) (*agentv1.SetAppsResult, error) {
	s.mu.Lock()
	s.setAppsReqs = append(s.setAppsReqs, req)
	s.mu.Unlock()
	return &agentv1.SetAppsResult{Success: true, Message: "ok"}, nil
}

func (s *setAppsProvisioning) snapshotSetAppsReqs() []*agentv1.SetAppsRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.SetAppsRequest, len(s.setAppsReqs))
	copy(out, s.setAppsReqs)
	return out
}

// installAppInstaller is an AppInstallerService stub that records
// InstallApp calls so tests can assert on the forwarded request payload.
type installAppInstaller struct {
	agentv1.UnimplementedAppInstallerServiceServer

	mu             sync.Mutex
	installAppReqs []*agentv1.InstallAppRequest
}

func (s *installAppInstaller) InstallApp(_ context.Context, req *agentv1.InstallAppRequest) (*agentv1.InstallAppResponse, error) {
	s.mu.Lock()
	s.installAppReqs = append(s.installAppReqs, req)
	s.mu.Unlock()
	return &agentv1.InstallAppResponse{JobId: "test-job-1"}, nil
}

func (s *installAppInstaller) snapshotInstallAppReqs() []*agentv1.InstallAppRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.InstallAppRequest, len(s.installAppReqs))
	copy(out, s.installAppReqs)
	return out
}

// startAppsStubAgent boots a bufconn-backed agent stub that registers
// both ProvisioningService (for SetApps) and AppInstallerService (for
// InstallApp) and returns a dialer for use with the pusher.
func startAppsStubAgent(t *testing.T) (*setAppsProvisioning, *installAppInstaller, func(uuid.UUID, string) (*agentclient.Client, error)) {
	t.Helper()

	provStub := &setAppsProvisioning{}
	appStub := &installAppInstaller{}

	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, provStub)
	agentv1.RegisterAppInstallerServiceServer(srv, appStub)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})

	dialer := func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
	return provStub, appStub, dialer
}

// TestApplyChangePusher_SetApps_DialsNodeAndForwards asserts that
// SetApps looks up the node, dials its AgentURL, forwards the request
// payload to the agent's ProvisioningService.SetApps, and returns the
// response. It also asserts that a node-not-found error propagates and
// that a dial error propagates.
func TestApplyChangePusher_SetApps_DialsNodeAndForwards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	provStub, _, dialer := startAppsStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	req := &agentv1.SetAppsRequest{
		Apps: []*agentv1.AppManifest{
			{Slug: "wordpress", Version: "6.5.0", ManifestJson: `{"slug":"wordpress"}`},
			{Slug: "joomla", Version: "5.1.0", ManifestJson: `{"slug":"joomla"}`},
		},
	}

	resp, err := pusher.SetApps(t.Context(), nodeID, req)
	if err != nil {
		t.Fatalf("SetApps: %v", err)
	}
	if !resp.Success {
		t.Fatalf("expected success=true, got: %+v", resp)
	}

	reqs := provStub.snapshotSetAppsReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent SetApps called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if len(got.Apps) != 2 {
		t.Fatalf("agent received %d apps, want 2", len(got.Apps))
	}
	if got.Apps[0].Slug != "wordpress" || got.Apps[0].Version != "6.5.0" {
		t.Errorf("unexpected first app manifest: %+v", got.Apps[0])
	}
	if got.Apps[1].Slug != "joomla" || got.Apps[1].Version != "5.1.0" {
		t.Errorf("unexpected second app manifest: %+v", got.Apps[1])
	}

	// Node-not-found error propagates.
	t.Run("node not found", func(t *testing.T) {
		_, err := pusher.SetApps(t.Context(), uuid.New(), req)
		if err == nil {
			t.Fatal("SetApps on unknown node must return an error")
		}
	})

	// Dial error propagates.
	t.Run("dial error", func(t *testing.T) {
		brokenDialer := func(uuid.UUID, string) (*agentclient.Client, error) {
			return nil, errors.New("connection refused")
		}
		p2 := service.NewApplyChangePusher(db, quietLogger(), nil)
		p2.WithDialer(brokenDialer)
		_, err := p2.SetApps(t.Context(), nodeID, req)
		if err == nil {
			t.Fatal("SetApps with broken dialer must return an error")
		}
	})
}

// TestApplyChangePusher_InstallApp_ForwardsRequest asserts that
// InstallApp looks up the node, dials its AgentURL, forwards the
// request payload to the agent's AppInstallerService.InstallApp, and
// returns the response. It also asserts that node-not-found and dial
// errors propagate.
func TestApplyChangePusher_InstallApp_ForwardsRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	_, appStub, dialer := startAppsStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	tenantID := uuid.NewString()
	req := &agentv1.InstallAppRequest{
		TenantId:     tenantID,
		Username:     "testuser",
		Slug:         "wordpress",
		Version:      "6.5.0",
		DocumentRoot: "/home/testuser/public_html",
		SiteDomain:   "example.com",
		SiteUrl:      "https://example.com",
		Inputs:       map[string]string{"admin_user": "admin"},
		Db:           map[string]string{"name": "testdb", "user": "testdb", "password": "secret"},
		Sizing:       map[string]string{"php_memory_limit": "256M"},
	}

	resp, err := pusher.InstallApp(t.Context(), nodeID, req)
	if err != nil {
		t.Fatalf("InstallApp: %v", err)
	}
	if resp.GetJobId() == "" {
		t.Fatalf("expected non-empty job_id in response, got: %+v", resp)
	}

	reqs := appStub.snapshotInstallAppReqs()
	if len(reqs) != 1 {
		t.Fatalf("agent InstallApp called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if got.TenantId != tenantID {
		t.Errorf("tenant_id: want %q got %q", tenantID, got.TenantId)
	}
	if got.Slug != "wordpress" || got.Version != "6.5.0" {
		t.Errorf("unexpected slug/version: %q/%q", got.Slug, got.Version)
	}
	if got.DocumentRoot != "/home/testuser/public_html" {
		t.Errorf("unexpected document_root: %q", got.DocumentRoot)
	}
	if got.Inputs["admin_user"] != "admin" {
		t.Errorf("inputs not forwarded: %v", got.Inputs)
	}

	// Node-not-found error propagates.
	t.Run("node not found", func(t *testing.T) {
		_, err := pusher.InstallApp(t.Context(), uuid.New(), req)
		if err == nil {
			t.Fatal("InstallApp on unknown node must return an error")
		}
	})

	// Dial error propagates.
	t.Run("dial error", func(t *testing.T) {
		brokenDialer := func(uuid.UUID, string) (*agentclient.Client, error) {
			return nil, errors.New("connection refused")
		}
		p2 := service.NewApplyChangePusher(db, quietLogger(), nil)
		p2.WithDialer(brokenDialer)
		_, err := p2.InstallApp(t.Context(), nodeID, req)
		if err == nil {
			t.Fatal("InstallApp with broken dialer must return an error")
		}
	})
}
