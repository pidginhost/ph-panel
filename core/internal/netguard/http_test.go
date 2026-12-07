package netguard_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/netguard/netguardtest"
)

// With the real resolver and dialer, a client that does not allow private
// targets must fail before connecting to the panel host's own loopback.
func TestHTTPClientRefusesALoopbackTarget(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	resp, err := netguard.New(netguard.Options{}).HTTPClient(2*time.Second, false).Post(srv.URL, "application/json", strings.NewReader("{}"))
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.Equal(t, netguard.ReasonBlocked, netguard.FailureReason(err))
	require.Zero(t, hits.Load())
}

// allowPrivate is the same switch Resolve and DialContext take; with it set
// the client reaches a private target. Tests use it to deliver to httptest.
func TestHTTPClientReachesAPrivateTargetWhenAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	resp, err := netguard.New(netguard.Options{}).HTTPClient(2*time.Second, true).Post(srv.URL, "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	resp.Body.Close() //nolint:errcheck
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

// An environment proxy would resolve and connect to the target itself, out of
// the guard's reach.
func TestHTTPClientIgnoresTheEnvironmentProxy(t *testing.T) {
	tr, ok := netguard.New(netguard.Options{}).HTTPClient(time.Second, false).Transport.(*http.Transport)
	require.True(t, ok)
	require.Nil(t, tr.Proxy)
}

// A redirect is refused outright. Following it would send the signed body to
// a second host the endpoint owner never registered, and the second hop is
// where a public receiver would bounce the panel to an internal address.
func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)

	for _, location := range []string{
		second.URL + "/internal",           // a private literal
		"http://next.example.test/landing", // a public name the guard would accept
	} {
		t.Run(location, func(t *testing.T) {
			first := httptest.NewServer(http.RedirectHandler(location, http.StatusFound))
			t.Cleanup(first.Close)
			guard := netguardtest.Routed(map[string]string{
				"hooks.example.test": first.Listener.Addr().String(),
				"next.example.test":  second.Listener.Addr().String(),
			})

			resp, err := guard.HTTPClient(2*time.Second, false).Post("http://hooks.example.test/in", "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			resp.Body.Close() //nolint:errcheck
			require.Equal(t, http.StatusFound, resp.StatusCode)
			require.Zero(t, secondHits.Load(), "the redirect target must never be contacted")
		})
	}
}

// A receiver can keep a connection open across deliveries. A later attempt
// still has to re-resolve and vet the current DNS answers, even over TLS.
func TestHTTPClientVetsEveryAttempt(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.TLS != nil {
					w.Header().Set("Test-Server-Name", r.TLS.ServerName)
				}
				w.WriteHeader(http.StatusOK)
			}))
			if scheme == "https" {
				srv.EnableHTTP2 = true
				srv.StartTLS()
			} else {
				srv.Start()
			}
			t.Cleanup(srv.Close)

			answers := []string{"93.184.216.34", "127.0.0.1"}
			var calls atomic.Int32
			guard := netguard.New(netguard.Options{
				Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
					n := int(calls.Add(1)) - 1
					return []netip.Addr{netip.MustParseAddr(answers[min(n, len(answers)-1)])}, nil
				},
				Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, srv.Listener.Addr().String())
				},
			})
			client := guard.HTTPClient(2*time.Second, false)
			t.Cleanup(client.CloseIdleConnections)
			if scheme == "https" {
				roots := x509.NewCertPool()
				roots.AddCert(srv.Certificate())
				transport, ok := client.Transport.(*http.Transport)
				require.True(t, ok)
				transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			}

			target := scheme + "://example.com/in"
			resp, err := client.Post(target, "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			resp.Body.Close() //nolint:errcheck
			require.Equal(t, http.StatusOK, resp.StatusCode)
			if scheme == "https" {
				require.Equal(t, "example.com", resp.Header.Get("Test-Server-Name"), "pinning the IP must preserve TLS SNI")
			}

			resp, err = client.Post(target, "application/json", strings.NewReader("{}"))
			if resp != nil {
				resp.Body.Close() //nolint:errcheck
			}
			require.ErrorIs(t, err, netguard.ErrBlockedAddress)
			require.EqualValues(t, 2, calls.Load())
			require.EqualValues(t, 1, hits.Load(), "the refused attempt must not reach the receiver")
		})
	}
}

func TestHTTPClientBoundsResolutionAfterRequestTimeout(t *testing.T) {
	stopped := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	guard := netguard.New(netguard.Options{
		Lookup: func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
			defer close(stopped)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return nil, errors.New("test cleanup")
			}
		},
	})
	client := guard.HTTPClient(50*time.Millisecond, false)
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Post("http://slow-dns.example.test/", "application/json", strings.NewReader("{}"))
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	require.Error(t, err)
	require.Equal(t, netguard.ReasonTimeout, netguard.FailureReason(err))
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("DNS work outlived the request timeout and still occupies a goroutine")
	}
}

func TestHTTPClientTriesEveryVettedAddress(t *testing.T) {
	for _, stall := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "timeout"}[stall], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			var lookups atomic.Int32
			var dials atomic.Int32
			guard := netguard.New(netguard.Options{
				Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
					lookups.Add(1)
					return []netip.Addr{netip.MustParseAddr("2606:4700::1111"), netip.MustParseAddr("1.1.1.1")}, nil
				},
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					dials.Add(1)
					if addr == "[2606:4700::1111]:80" {
						if stall {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						return nil, errors.New("network unreachable")
					}
					if addr != "1.1.1.1:80" {
						return nil, errors.New("dial did not use the vetted address")
					}
					var d net.Dialer
					return d.DialContext(ctx, network, srv.Listener.Addr().String())
				},
			})
			client := guard.HTTPClient(time.Second, false)
			t.Cleanup(client.CloseIdleConnections)
			resp, err := client.Post("http://dualstack.example.test/", "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			resp.Body.Close() //nolint:errcheck
			require.Equal(t, http.StatusNoContent, resp.StatusCode)
			require.EqualValues(t, 1, lookups.Load(), "fallback must use the original vetted answer")
			require.EqualValues(t, 2, dials.Load())
		})
	}
}

// The raw error from a failed delivery names the address, the port state,
// and sometimes a greeting the target sent back. FailureReason reduces it to
// a fixed category that is safe to show the person who supplied the URL.
func TestFailureReasonNeverCarriesTheTargetsWords(t *testing.T) {
	banner := startBannerServer(t, "SSH-2.0-OpenSSH_9.6p1 internal-build-7\r\n")
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(plain.Close)
	selfSigned := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(selfSigned.Close)
	stall := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-stall
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(stall) })
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closedAddr := closed.Addr().String()
	require.NoError(t, closed.Close())

	guard := netguardtest.Routed(map[string]string{
		"banner.example.test":  banner,
		"plain.example.test":   plain.Listener.Addr().String(),
		"tls.example.test":     selfSigned.Listener.Addr().String(),
		"slow.example.test":    slow.Listener.Addr().String(),
		"refused.example.test": closedAddr,
	})
	// Only the stalled server is meant to hit the deadline. The others must
	// fail for their own reason however slow a loaded -race runner makes
	// the TLS handshake, so they get a deadline they cannot reach.
	client := guard.HTTPClient(30*time.Second, false)
	timeoutClient := guard.HTTPClient(300*time.Millisecond, false)

	for _, tc := range []struct {
		url    string
		reason string
		// leak is text the raw error carries that the reason must not.
		leak string
	}{
		{"http://banner.example.test/", netguard.ReasonConnection, "internal-build-7"},
		{"https://tls.example.test/", netguard.ReasonTLS, "tls.example.test"},
		{"https://plain.example.test/", netguard.ReasonTLS, "plain.example.test"},
		{"http://slow.example.test/", netguard.ReasonTimeout, "slow.example.test"},
		{"http://refused.example.test/", netguard.ReasonConnection, "refused"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			c := client
			if tc.reason == netguard.ReasonTimeout {
				c = timeoutClient
			}
			resp, err := c.Post(tc.url, "application/json", strings.NewReader("{}"))
			if resp != nil {
				resp.Body.Close() //nolint:errcheck
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.leak, "the raw error is the leak this guards against")
			reason := netguard.FailureReason(err)
			require.Equal(t, tc.reason, reason)
			require.NotContains(t, reason, tc.leak)
		})
	}
}

func TestFailureReasonClassifiesWrappedErrors(t *testing.T) {
	require.Equal(t, netguard.ReasonBlocked, netguard.FailureReason(
		errors.Join(errors.New("post"), netguard.ErrBlockedAddress)))
	require.Equal(t, netguard.ReasonTimeout, netguard.FailureReason(
		errors.Join(errors.New("post"), context.DeadlineExceeded)))
	require.Equal(t, netguard.ReasonPort, netguard.FailureReason(
		errors.Join(errors.New("post"), netguard.ErrBlockedPort)))
	require.Equal(t, netguard.ReasonConnection, netguard.FailureReason(errors.New("anything else")))
}

// CheckHost is the save-time half: it refuses what is internal on its face,
// without a DNS lookup, so the API can answer with a clear error. Names that
// pass can still resolve somewhere internal; the dialer catches those. With
// allowPrivate, as for an operator's alert channel, only a malformed host is
// refused.
func TestCheckHost(t *testing.T) {
	for _, tc := range []struct {
		host    string
		blocked bool
		invalid bool
	}{
		{host: "hooks.example.com"},
		{host: "hooks.example.com."},
		{host: "93.184.216.34"},
		{host: "2606:2800:220:1:248:1893:25c8:1946"},
		{host: "xn--bcher-kva.example"},
		{host: "bücher.example"},
		{host: "bücher.example."},
		{host: "bücher.example\u3002"},
		{host: "alert_manager.internal", blocked: true},
		{host: strings.Repeat("a", 63), blocked: true},
		{host: strings.Repeat("a.", 126) + "a"},
		{host: strings.Repeat("a.", 126) + "a."},
		{host: "127.0.0.1", blocked: true},
		{host: "::1", blocked: true},
		{host: "::ffff:10.0.0.1", blocked: true},
		{host: "10.1.2.3", blocked: true},
		{host: "169.254.169.254", blocked: true},
		{host: "fe80::1%eth0", blocked: true},
		{host: "localhost", blocked: true},
		{host: "LocalHost.", blocked: true},
		{host: "api.localhost", blocked: true},
		{host: "metadata", blocked: true},
		{host: "printer.local", blocked: true},
		{host: "db.internal", blocked: true},
		{host: "nas.home.arpa", blocked: true},
		{host: "127.1", invalid: true},
		{host: "0x7f.0.0.1", invalid: true},
		{host: "2130706433", invalid: true},
		{host: "hooks.example.0x10", invalid: true},
		{host: "localhost..", invalid: true},
		{host: "hooks..example.com", invalid: true},
		{host: "bücher.example..", invalid: true},
		{host: "bücher.\u200dexample", invalid: true},
		{host: "::gg", invalid: true},
		{host: "fe80::1%", invalid: true},
		{host: "ops:receiver", invalid: true},
		{host: "bad!name", invalid: true},
		{host: "-alertmanager", invalid: true},
		{host: "alertmanager-", invalid: true},
		{host: strings.Repeat("a", 64), invalid: true},
		{host: strings.Repeat("a.", 127) + "a", invalid: true},
		{host: "", invalid: true},
	} {
		t.Run(tc.host, func(t *testing.T) {
			err := netguard.CheckHost(tc.host, false)
			switch {
			case tc.blocked:
				require.ErrorIs(t, err, netguard.ErrBlockedAddress)
			case tc.invalid:
				require.Error(t, err)
				require.NotErrorIs(t, err, netguard.ErrBlockedAddress,
					"a malformed host is a typo to fix, not a policy refusal")
			default:
				require.NoError(t, err)
			}

			err = netguard.CheckHost(tc.host, true)
			if tc.invalid {
				require.Error(t, err)
				require.NotErrorIs(t, err, netguard.ErrBlockedAddress)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// A client built with a port list connects only to those ports. Without it a
// tenant URL on any port turns the panel into a port scanner for whatever is
// reachable from it. The port is checked on every connection, so a URL saved
// before the rule existed is refused when it is used, not only when saved.
func TestHTTPClientRefusesAPortOutsideTheList(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	guard := netguardtest.Routed(map[string]string{"hooks.example.test": srv.Listener.Addr().String()})
	client := guard.HTTPClient(2*time.Second, false, 80, 443)

	for _, target := range []string{
		"http://hooks.example.test:22/in",
		"http://hooks.example.test:8080/in",
		"https://hooks.example.test:8443/in",
		"http://hooks.example.test:0/in",
	} {
		t.Run(target, func(t *testing.T) {
			resp, err := client.Post(target, "application/json", strings.NewReader("{}"))
			if resp != nil {
				resp.Body.Close() //nolint:errcheck
			}
			require.ErrorIs(t, err, netguard.ErrBlockedPort)
			require.NotErrorIs(t, err, netguard.ErrBlockedAddress, "the address was fine; the port is what was refused")
			require.Equal(t, netguard.ReasonPort, netguard.FailureReason(err))
		})
	}
	require.Zero(t, hits.Load(), "a refused port must never be dialed")

	for _, target := range []string{"http://hooks.example.test/in", "http://hooks.example.test:80/in", "http://hooks.example.test:443/in"} {
		resp, err := client.Post(target, "application/json", strings.NewReader("{}"))
		require.NoError(t, err, target)
		resp.Body.Close() //nolint:errcheck
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
	require.EqualValues(t, 3, hits.Load())
}

// The address is vetted before the port, so a blocked target reads as a
// blocked address whatever port it names.
func TestHTTPClientReportsABlockedAddressBeforeAPort(t *testing.T) {
	resp, err := netguard.New(netguard.Options{}).HTTPClient(2*time.Second, false, 80, 443).
		Post("http://127.0.0.1:8080/in", "application/json", strings.NewReader("{}"))
	if resp != nil {
		resp.Body.Close() //nolint:errcheck
	}
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.Equal(t, netguard.ReasonBlocked, netguard.FailureReason(err))
}

func startBannerServer(t *testing.T, banner string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() }) //nolint:errcheck
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Answer after the request arrives, as a service replying to
			// it would, so the client parses the reply as a response.
			conn.Read(make([]byte, 4096)) //nolint:errcheck // any request is enough
			conn.Write([]byte(banner))    //nolint:errcheck // the client side is what the test reads
			conn.Close()                  //nolint:errcheck
		}
	}()
	return ln.Addr().String()
}
