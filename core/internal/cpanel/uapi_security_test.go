package cpanel

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

type uapiRoundTripFunc func(*http.Request) (*http.Response, error)

func (f uapiRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type uapiErrorReader struct{ err error }

func (r uapiErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestUAPITransportPolicy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	t.Setenv("NO_PROXY", "")
	c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: "secret"})
	require.NoError(t, err)
	tr := c.http.Transport.(*http.Transport)
	require.Nil(t, tr.Proxy, "a CONNECT proxy resolves the source outside netguard")
	require.NotNil(t, tr.DialContext)
	require.False(t, tr.TLSClientConfig.InsecureSkipVerify)
	require.Empty(t, tr.TLSClientConfig.ServerName, "TLS must use the request hostname")
}

func TestUAPIRefusesRedirects(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var received atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"status":1}`)
			}))
			defer target.Close()
			source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/execute/Ftp/add_ftp", status)
			}))
			defer source.Close()
			u, err := url.Parse(source.URL)
			require.NoError(t, err)
			c, err := NewUAPIClient(UAPIConfig{Host: u.Hostname(), Username: "bob", Token: "secret", AllowPrivateNetworks: true, InsecureSkipTLSVerify: true})
			require.NoError(t, err)
			c.baseURL = source.URL
			err = c.AddFTP(t.Context(), "mig", "ftp-secret")
			require.Error(t, err)
			require.Zero(t, received.Load(), "neither the auth header nor the POST body may leave the HTTPS endpoint")
		})
	}
}

func TestUAPIRedactsAllResponseErrors(t *testing.T) {
	token := "123456789012345678901234567890"
	cases := []struct {
		name, body            string
		readErr, transportErr error
	}{
		{name: "transport", transportErr: errors.New("dial failed " + token)},
		{name: "read", readErr: errors.New("read failed " + token)},
		{name: "envelope", body: `{"status":` + token + `}`},
		{name: "data", body: `{"status":1,"data":{"main_domain":` + token + `}}`},
		{name: "api", body: `{"status":0,"errors":["rejected ` + token + `"]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: token})
			require.NoError(t, err)
			c.http.Transport = uapiRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				require.NotContains(t, r.URL.String(), token)
				if tc.transportErr != nil {
					return nil, tc.transportErr
				}
				var body io.Reader = strings.NewReader(tc.body)
				if tc.readErr != nil {
					body = uapiErrorReader{tc.readErr}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(body)}, nil
			})
			_, err = c.Probe(t.Context())
			require.Error(t, err)
			require.NotContains(t, err.Error(), token)
		})
	}
}

// An owner or a reseller names the cPanel source. The panel host and the
// fleet nodes are public, so the address-class rule passes them; the deny
// list keeps a source from being aimed at them, both when the client is built
// directly and when the migration service builds it for a probe or a job.
func TestUAPIRefusesAFleetSource(t *testing.T) {
	deny := func(context.Context) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
	}

	c, err := NewUAPIClient(UAPIConfig{Host: "93.184.216.10", Port: 22, Username: "bob", Token: "secret", Deny: deny})
	require.NoError(t, err)
	_, err = c.Probe(t.Context())
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)

	svc := NewMigrationService(MigrationDeps{Deny: deny})
	_, err = svc.Probe(t.Context(), ProbeInput{Host: "93.184.216.10", Username: "bob", Token: "secret"})
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
}

func TestUAPIPreservesErrorIdentity(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, netguard.ErrBlockedAddress} {
		c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: "secret"})
		require.NoError(t, err)
		c.http.Transport = uapiRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, cause })
		_, err = c.Probe(t.Context())
		require.ErrorIs(t, err, cause)
	}
}

func TestUAPIRejectsHTTPFailuresAndOversizedReplies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unauthorized", 401, `{"status":1}`, ErrTokenRejected},
		{"forbidden", 403, `{"status":1}`, ErrTokenRejected},
		{"server failure", 500, `{"status":1}`, nil},
		{"oversize", 200, `{"status":1}` + strings.Repeat(" ", 8<<20), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: "secret"})
			require.NoError(t, err)
			c.http.Transport = uapiRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			err = c.DeleteFTP(t.Context(), "mig")
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			}
		})
	}
}

func TestUAPIReportsHTMLBeforeReadingTheBody(t *testing.T) {
	c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: "secret"})
	require.NoError(t, err)
	c.http.Transport = uapiRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(uapiErrorReader{io.ErrUnexpectedEOF})}, nil
	})
	_, err = c.Probe(t.Context())
	require.ErrorIs(t, err, ErrTokenRejected)
}

func TestUAPIVerifiesHostnameAfterPinnedDial(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		name                     string
		trust, insecure, success bool
	}{
		{"example.com", true, false, true},
		{"wrong.example", true, false, false},
		{"example.com", false, false, false},
		{"wrong.example", false, true, true},
	} {
		t.Run(fmt.Sprintf("%s/trust=%t/insecure=%t", tc.name, tc.trust, tc.insecure), func(t *testing.T) {
			c, err := NewUAPIClient(UAPIConfig{Host: tc.name, Username: "bob", Token: "secret", InsecureSkipTLSVerify: tc.insecure})
			require.NoError(t, err)
			tr := c.http.Transport.(*http.Transport)
			defer tr.CloseIdleConnections()
			if tc.trust {
				tr.TLSClientConfig.RootCAs = x509.NewCertPool()
				tr.TLSClientConfig.RootCAs.AddCert(server.Certificate())
			}
			var lookups atomic.Int32
			guard := netguard.New(netguard.Options{
				Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
					lookups.Add(1)
					return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
				},
				Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					if address != "93.184.216.34:2083" {
						return nil, fmt.Errorf("unexpected dial address %q", address)
					}
					var dialer net.Dialer
					return dialer.DialContext(ctx, network, server.Listener.Addr().String())
				},
			})
			tr.DialContext = guard.DialContext(false)
			before := received.Load()
			err = c.DeleteFTP(t.Context(), "mig")
			if tc.success {
				require.NoError(t, err)
				require.Equal(t, before+1, received.Load())
			} else {
				require.Error(t, err)
				require.Equal(t, before, received.Load())
			}
			require.Equal(t, int32(1), lookups.Load(), "TLS must not resolve the hostname again after the guarded dial")
		})
	}
}

func TestUAPIRedactionPreservesWrappedCancellation(t *testing.T) {
	c, err := NewUAPIClient(UAPIConfig{Host: "source.example", Username: "bob", Token: "secret"})
	require.NoError(t, err)
	c.http.Transport = uapiRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("secret: %w", context.Canceled) })
	_, err = c.Probe(t.Context())
	require.ErrorIs(t, err, context.Canceled)
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		require.NotContains(t, cause.Error(), "secret")
	}
}
