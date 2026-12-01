package push

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countingListener accepts TCP connections on loopback and counts them,
// so a test can prove whether the sender connected at all.
func countingListener(t *testing.T) (port int, accepted *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted = &atomic.Int32{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, accepted
}

// TestNewSender_DefaultClientRefusesNonPublicTarget covers a stored
// endpoint whose name resolves to loopback. Registration only rejects
// address literals and private-use names, so the production client has
// to refuse the connection itself.
func TestNewSender_DefaultClientRefusesNonPublicTarget(t *testing.T) {
	port, accepted := countingListener(t)
	s := newSenderForTest(t)
	sub := newSubscription(t, "https://localhost:"+strconv.Itoa(port)+"/push")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := s.Send(ctx, sub, []byte(`{}`))
	if err == nil {
		t.Fatal("send to a loopback target succeeded")
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("error does not report a blocked address: %v", err)
	}
	if n := accepted.Load(); n != 0 {
		t.Fatalf("sender opened %d connection(s) to a loopback target", n)
	}
}

func TestNewSender_DefaultClientRefusesLoopbackOnHTTPSPort(t *testing.T) {
	s := newSenderForTest(t)
	t.Cleanup(s.httpClient.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := s.Send(ctx, newSubscription(t, "https://localhost/push"), []byte(`{}`))
	require.ErrorIs(t, err, ErrBlockedAddress)
	require.NotContains(t, err.Error(), "port ", "the resolved IP must be blocked independently of the port")
}

func TestEndpointClientBoundsIdleConnectionsAcrossHosts(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer origin.Close()
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	client := newEndpointClient(endpointClientConfig{
		checkDial: func(string, string) error { return nil },
		tls: &tls.Config{
			RootCAs:    roots,
			ServerName: origin.Certificate().DNSNames[0],
			MinVersion: tls.VersionTLS12,
		},
	})
	defer client.CloseIdleConnections()
	tr := client.Transport.(*http.Transport)
	dial := tr.DialContext
	// Distinct endpoint hosts share a local service, but retain separate pool keys.
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, origin.Listener.Addr().String())
	}

	request := func(host int) bool {
		t.Helper()
		var reused atomic.Bool
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) },
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("https://push-%d.example/push", host), nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		closeResponseBody(resp)
		require.Equal(t, http.StatusCreated, resp.StatusCode)
		return reused.Load()
	}

	// Bound the total idle pool even when subscriptions use distinct hosts.
	for host := range 101 {
		require.False(t, request(host))
	}
	require.True(t, request(100), "the most recent connection should remain reusable")
	require.False(t, request(0), "the oldest connection must be evicted across hosts")
}

func TestNewSender_DefaultClientIgnoresEnvironmentProxy(t *testing.T) {
	s := newSenderForTest(t)
	tr, ok := s.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("default transport is %T, want *http.Transport", s.httpClient.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("default push client consults a proxy; the proxy would dial the endpoint outside the address check")
	}
}

// TestEndpointClientDoesNotFollowRedirects proves a push service
// answering with a redirect cannot bounce the signed request to another
// host. The address check is relaxed only so the loopback test servers
// are reachable.
func TestEndpointClientDoesNotFollowRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer target.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	roots.AddCert(target.Certificate())
	client := newEndpointClient(endpointClientConfig{
		checkDial: func(string, string) error { return nil },
		tls:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	})
	s := newSenderForTest(t, client)

	res, err := s.Send(context.Background(), newSubscription(t, origin.URL+"/push"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatal("redirect was followed to another host")
	}
	if res.StatusCode != http.StatusTemporaryRedirect || res.Outcome != OutcomeRejected {
		t.Fatalf("redirect result = %+v, want a rejected 307", res)
	}
}

func TestCheckPublicDial(t *testing.T) {
	cases := []struct {
		network, address string
		allowed          bool
	}{
		{"tcp4", "93.184.216.34:443", true},
		{"tcp6", "[2606:2800:220:1:248:1893:25c8:1946]:443", true},
		{"tcp4", "93.184.216.34:8443", false},
		{"tcp4", "127.0.0.1:443", false},
		{"tcp4", "10.1.2.3:443", false},
		{"tcp4", "172.16.0.1:443", false},
		{"tcp4", "192.168.1.1:443", false},
		{"tcp4", "169.254.169.254:443", false},
		{"tcp4", "100.64.0.1:443", false},
		{"tcp4", "0.0.0.0:443", false},
		{"tcp4", "224.0.0.1:443", false},
		{"tcp4", "255.255.255.255:443", false},
		{"tcp6", "[::1]:443", false},
		{"tcp6", "[fe80::1]:443", false},
		{"tcp6", "[fd00::1]:443", false},
		{"tcp6", "[::ffff:10.0.0.1]:443", false},
		{"tcp6", "[64:ff9b::a00:1]:443", false},
		{"tcp6", "[2001:db8::1]:443", false},
		{"tcp6", "[fec0::1]:443", false},
		{"tcp6", "[feff:ffff::1]:443", false},
		{"tcp6", "[64:ff9b::a00:1%eth0]:443", false},
		{"tcp6", "[2002:7f00:1::%eth0]:443", false},
		{"tcp6", "[2606:4700:4700::1111%eth0]:443", false},
		{"udp4", "93.184.216.34:443", false},
		{"tcp4", "not-an-address", false},
	}
	for _, c := range cases {
		err := checkPublicDial(c.network, c.address)
		if c.allowed && err != nil {
			t.Errorf("%s %s refused: %v", c.network, c.address, err)
		}
		if !c.allowed {
			if err == nil {
				t.Errorf("%s %s allowed", c.network, c.address)
			} else if !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("%s %s refusal does not wrap ErrBlockedAddress: %v", c.network, c.address, err)
			}
		}
	}
}

func TestIsPublicAddr(t *testing.T) {
	for _, s := range []string{"93.184.216.34", "::ffff:93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"} {
		if !IsPublicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s reported non-public", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "::ffff:192.168.0.1", "3fff::1", "::a00:1", "2002::1", "5f00::1", "100:0:0:1::1", "4000::1"} {
		if IsPublicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s reported public", s)
		}
	}
}

func TestIsPublicAddrRejectsSiteLocalAndZones(t *testing.T) {
	for _, address := range []string{
		"fec0::1", "feff:ffff::1", "fec0::1%eth0",
		"64:ff9b::a00:1%eth0", "2002:7f00:1::%eth0", "2001:db8::1%eth0",
		"2606:4700:4700::1111%eth0", "::ffff:93.184.216.34%eth0",
	} {
		t.Run(address, func(t *testing.T) {
			require.False(t, IsPublicAddr(netip.MustParseAddr(address)))
		})
	}
	require.False(t, IsPublicAddr(netip.Addr{}))
}
