package cpanel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// A reseller names the source host and port and reads the probe's answer.
// The raw error names the resolved address and the port's state, and quotes
// whatever the target sent back; returned verbatim it is a port scanner and
// a banner grabber. The answer is one of a few fixed reasons instead.
func TestProbeFailureReasonCarriesNoSourceText(t *testing.T) {
	const leak = "internal-build-7"
	banner := startProbeBanner(t, "SSH-2.0-OpenSSH_9.6p1 "+leak+"\r\n")
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, leak)
	}))
	t.Cleanup(plain.Close)
	html := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>"+leak+"</html>")
	}))
	t.Cleanup(html.Close)
	garbage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"`+leak+`":`)
	}))
	t.Cleanup(garbage.Close)
	refusedByAPI := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":0,"errors":["`+leak+`"]}`)
	}))
	t.Cleanup(refusedByAPI.Close)
	stall := make(chan struct{})
	slow := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stall }))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(stall) })
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closedAddr := closed.Addr().String()
	require.NoError(t, closed.Close())

	for _, tc := range []struct {
		name, target, want string
		verify             bool
		timeout            time.Duration
	}{
		{"not tls", banner, ProbeSourceTLSFailed, false, 0},
		{"plain http", plain.Listener.Addr().String(), ProbeSourceTLSFailed, false, 0},
		{"untrusted certificate", html.Listener.Addr().String(), ProbeSourceTLSFailed, true, 0},
		{"html reply", html.Listener.Addr().String(), ProbeSourceAuthFailed, false, 0},
		{"not a uapi reply", garbage.Listener.Addr().String(), ProbeSourceNotCpanel, false, 0},
		{"uapi refusal", refusedByAPI.Listener.Addr().String(), ProbeSourceNotCpanel, false, 0},
		{"stalled", slow.Listener.Addr().String(), ProbeSourceTimeout, false, 300 * time.Millisecond},
		{"closed port", closedAddr, ProbeSourceUnreachable, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, port, err := net.SplitHostPort(tc.target)
			require.NoError(t, err)
			portNum, err := strconv.Atoi(port)
			require.NoError(t, err)
			c, err := NewUAPIClient(UAPIConfig{Host: host, Port: portNum, Username: "bob", Token: "secret",
				AllowPrivateNetworks: true, InsecureSkipTLSVerify: !tc.verify})
			require.NoError(t, err)
			ctx := t.Context()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			_, err = c.Probe(ctx)
			require.Error(t, err)
			reason := ProbeFailureReason(err)
			require.Equal(t, tc.want, reason, "raw error: %v", err)
			require.NotContains(t, reason, leak)
			require.NotContains(t, reason, port)
		})
	}

	t.Run("blocked address", func(t *testing.T) {
		c, err := NewUAPIClient(UAPIConfig{Host: "127.0.0.1", Username: "bob", Token: "secret"})
		require.NoError(t, err)
		_, err = c.Probe(t.Context())
		require.Equal(t, ProbeSourceNotPublic, ProbeFailureReason(err))
	})
}

// The probe and every job reach the source only on a port cPanel serves its
// API on, so neither can be pointed at an arbitrary service.
func TestProbeRefusesAPortCpanelDoesNotUse(t *testing.T) {
	deny := func(context.Context) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
	}
	svc := NewMigrationService(MigrationDeps{Deny: deny})
	for _, port := range []int{22, 80, 3306, 2082, 65535} {
		_, err := svc.Probe(t.Context(), ProbeInput{Host: "93.184.216.10", Port: port, Username: "bob", Token: "secret"})
		require.ErrorIs(t, err, ErrSourcePortNotAllowed, "port %d", port)
		require.Equal(t, ProbeSourcePortNotAllowed, ProbeFailureReason(err))
	}
	// The allowed ports get as far as the address check, which refuses this
	// fleet address before any connection is made.
	for _, port := range []int{0, 443, 2083, 2087} {
		_, err := svc.Probe(t.Context(), ProbeInput{Host: "93.184.216.10", Port: port, Username: "bob", Token: "secret"})
		require.Equal(t, ProbeSourceNotPublic, ProbeFailureReason(err), "port %d", port)
	}

	_, err := svc.Probe(t.Context(), ProbeInput{Host: "bad host/", Username: "bob", Token: "secret"})
	require.Equal(t, ProbeSourceInvalid, ProbeFailureReason(err))
	require.NotContains(t, ProbeFailureReason(err), "bad host")

	// A job saved on another port before the rule existed is refused when
	// it next reaches the source.
	_, err = svc.clientFor(jobOnPort(22), "secret")
	require.ErrorIs(t, err, ErrSourcePortNotAllowed)
}

func jobOnPort(port int) (job models.CpanelMigration) {
	job.SourceHost = "cpanel.example.com"
	job.SourcePort = port
	job.SourceUsername = "bob"
	return job
}

func startProbeBanner(t *testing.T, banner string) string {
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
			conn.Read(make([]byte, 4096)) //nolint:errcheck // any request is enough
			conn.Write([]byte(banner))    //nolint:errcheck // the client side is what the test reads
			conn.Close()                  //nolint:errcheck
		}
	}()
	return ln.Addr().String()
}
