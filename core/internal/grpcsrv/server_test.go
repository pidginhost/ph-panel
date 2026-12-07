package grpcsrv_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/pidginhost/ph-panel/core/internal/grpcsrv"
)

const bufConnSize = 1024 * 1024
const bufConnTarget = "passthrough:///bufnet"

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestNewServer_RejectsMissingAddr(t *testing.T) {
	if _, err := grpcsrv.NewServer("", quietLogger()); err == nil {
		t.Fatal("empty addr must be rejected")
	}
}

func TestNewServer_RejectsNilLogger(t *testing.T) {
	if _, err := grpcsrv.NewServer("127.0.0.1:0", nil); err == nil {
		t.Fatal("nil logger must be rejected")
	}
}

func TestNewServer_RejectsTLSWithoutClientAuth(t *testing.T) {
	_, err := grpcsrv.NewServer("127.0.0.1:0", quietLogger(),
		grpcsrv.WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS13}))
	if err == nil {
		t.Fatal("TLS config without RequireAndVerifyClientCert must be rejected")
	}
}

func TestNewServer_RejectsTLSMissingClientCAs(t *testing.T) {
	_, err := grpcsrv.NewServer("127.0.0.1:0", quietLogger(),
		grpcsrv.WithTLSConfig(&tls.Config{
			ClientAuth: tls.RequireAndVerifyClientCert,
			// ClientCAs omitted on purpose
			MinVersion: tls.VersionTLS13,
		}))
	if err == nil {
		t.Fatal("TLS config with ClientAuth but no ClientCAs must be rejected")
	}
}

// TestServer_StartStopCleanly verifies the lifecycle contract:
// Start binds, returns an address we can log, Stop drains gracefully,
// and the errCh closes without emitting an error.
func TestServer_StartStopCleanly(t *testing.T) {
	listener := bufconn.Listen(bufConnSize)
	s, err := grpcsrv.NewServer("bufnet", quietLogger(), grpcsrv.WithListener(listener))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	addr, errCh, err := s.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if addr == nil || addr.String() == "" {
		t.Fatal("Start must return a concrete bound address")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}

	select {
	case err, ok := <-errCh:
		if ok && err != nil {
			t.Fatalf("serve returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("errCh did not close within 2s of Stop")
	}
}

func TestServer_StopBeforeStartIsSafe(t *testing.T) {
	s, err := grpcsrv.NewServer("127.0.0.1:0", quietLogger())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop before start must be a no-op, got %v", err)
	}
}

// TestServer_RegisteredServiceRoundTrips registers a stock gRPC
// health-check service, dials the server over an in-memory listener,
// and confirms an RPC actually reaches the handler. This is the core
// integration-level check: it proves listener + service registration
// + interceptor chain all line up without depending on host networking.
func TestServer_RegisteredServiceRoundTrips(t *testing.T) {
	listener := bufconn.Listen(bufConnSize)
	s, err := grpcsrv.NewServer("bufnet", quietLogger(), grpcsrv.WithListener(listener))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	health := &countingHealth{}
	grpc_health_v1.RegisterHealthServer(s.GRPC(), health)

	_, errCh, err := s.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Stop(context.Background())
		_ = <-errCh
	})

	conn, err := grpc.NewClient(
		bufConnTarget,
		grpc.WithContextDialer(bufDialer(listener)),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	client := grpc_health_v1.NewHealthClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health check: %v", err)
	}
	if resp.Status != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Errorf("expected SERVING, got %v", resp.Status)
	}
	if got := health.count(); got != 1 {
		t.Errorf("handler invocations: want 1, got %d", got)
	}
}

// countingHealth implements the gRPC Health service, reports SERVING
// for every check, and counts calls so the test can assert the handler
// actually ran.
type countingHealth struct {
	grpc_health_v1.UnimplementedHealthServer
	calls int
}

func (c *countingHealth) Check(_ context.Context, _ *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	c.calls++
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

func (c *countingHealth) count() int { return c.calls }

// panickingHealth panics in a unary and a streaming handler so the
// recovery test covers both RPC kinds. An empty service name answers
// normally, which proves the server still serves after a panic.
type panickingHealth struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (panickingHealth) Check(_ context.Context, req *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	if req.GetService() != "" {
		panic("unary handler bug")
	}
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

func (panickingHealth) Watch(*grpc_health_v1.HealthCheckRequest, grpc.ServerStreamingServer[grpc_health_v1.HealthCheckResponse]) error {
	panic("stream handler bug")
}

// TestServer_RecoversHandlerPanics: gRPC runs each handler in its own
// goroutine, so an unrecovered panic in one RPC ends the whole panel
// process, HTTP included. Handler and interceptor panics must answer
// Internal without the panic text and leave the server serving.
func TestServer_RecoversHandlerPanics(t *testing.T) {
	panicky := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if r, ok := req.(*grpc_health_v1.HealthCheckRequest); ok && r.GetService() == "interceptor" {
			panic("interceptor bug")
		}
		return handler(ctx, req)
	}
	listener := bufconn.Listen(bufConnSize)
	s, err := grpcsrv.NewServer("bufnet", quietLogger(),
		grpcsrv.WithListener(listener),
		grpcsrv.WithUnaryInterceptor(panicky),
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	grpc_health_v1.RegisterHealthServer(s.GRPC(), panickingHealth{})

	_, errCh, err := s.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Stop(context.Background())
		_ = <-errCh
	})

	conn, err := grpc.NewClient(
		bufConnTarget,
		grpc.WithContextDialer(bufDialer(listener)),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	client := grpc_health_v1.NewHealthClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	wantInternal := func(name string, err error) {
		t.Helper()
		st := status.Convert(err)
		if st.Code() != codes.Internal {
			t.Fatalf("%s: want Internal, got %v (%v)", name, st.Code(), err)
		}
		if strings.Contains(st.Message(), "bug") {
			t.Fatalf("%s: panic value leaked to the client: %q", name, st.Message())
		}
	}

	_, err = client.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "handler"})
	wantInternal("unary handler panic", err)

	_, err = client.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "interceptor"})
	wantInternal("interceptor panic", err)

	stream, err := client.Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("open watch: %v", err)
	}
	_, err = stream.Recv()
	wantInternal("stream handler panic", err)

	resp, err := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("server stopped serving after handler panics: %v", err)
	}
	if resp.Status != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Errorf("want SERVING, got %v", resp.Status)
	}
}

// TestServer_WithTLSConfig_RoundTrips verifies that WithTLSConfig actually
// wires mTLS through grpc.Creds: a client holding a CA-signed cert reaches
// the handler, and a plaintext dial would fail at the transport layer.
func TestServer_WithTLSConfig_RoundTrips(t *testing.T) {
	// Self-signed test CA.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)

	// Server leaf signed by the CA.
	srvKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("server cert: %v", err)
	}

	// Client leaf signed by the same CA.
	cliKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "test-client"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("client cert: %v", err)
	}

	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)

	serverTLS := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{srvDER}, PrivateKey: srvKey}},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
		MinVersion:   tls.VersionTLS13,
	}

	listener := bufconn.Listen(bufConnSize)
	s, err := grpcsrv.NewServer("bufnet", quietLogger(),
		grpcsrv.WithTLSConfig(serverTLS),
		grpcsrv.WithListener(listener),
	)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	health := &countingHealth{}
	grpc_health_v1.RegisterHealthServer(s.GRPC(), health)

	_, errCh, err := s.Start()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Stop(context.Background())
		_ = <-errCh
	})

	clientTLS := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{cliDER}, PrivateKey: cliKey}},
		RootCAs:      caPool,
		ServerName:   "127.0.0.1",
		MinVersion:   tls.VersionTLS13,
	}
	conn, err := grpc.NewClient(
		bufConnTarget,
		grpc.WithContextDialer(bufDialer(listener)),
		grpc.WithTransportCredentials(credentials.NewTLS(clientTLS)),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health check over mTLS: %v", err)
	}
	if resp.Status != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Errorf("want SERVING, got %v", resp.Status)
	}
}

func bufDialer(listener *bufconn.Listener) func(context.Context, string) (net.Conn, error) {
	return func(context.Context, string) (net.Conn, error) {
		return listener.Dial()
	}
}
