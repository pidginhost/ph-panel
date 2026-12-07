package proxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// pipeAgentClient answers every request with status and a body read from
// the returned pipe, so a test decides when upstream bytes arrive.
func pipeAgentClient(t *testing.T, status int) (*davclient.Client, *io.PipeWriter) {
	t.Helper()
	pr, pw := io.Pipe()
	client, err := davclient.NewClient(davclient.Config{
		AgentBaseURL: "http://agent-stream.test",
		HTTPClient: &http.Client{Transport: proxyRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
				Body:       pr,
				Request:    r,
			}, nil
		})},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pw.Close() })
	return client, pw
}

// firstWriteRecorder signals the first body write the handler makes.
type firstWriteRecorder struct {
	*httptest.ResponseRecorder
	once  sync.Once
	wrote chan struct{}
}

func newFirstWriteRecorder() *firstWriteRecorder {
	return &firstWriteRecorder{ResponseRecorder: httptest.NewRecorder(), wrote: make(chan struct{})}
}

func (r *firstWriteRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseRecorder.Write(p)
	r.once.Do(func() { close(r.wrote) })
	return n, err
}

// assertStreamsUpstream proves h relays upstream bytes as they arrive
// instead of buffering the whole agent response, and that it does so
// only after the revealed password slice has been zeroed.
func assertStreamsUpstream(t *testing.T, h http.Handler, req *http.Request, rev *fakeRevealer, pw *io.PipeWriter, wantStatus int) {
	t.Helper()
	rec := newFirstWriteRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()
	go func() { _, _ = pw.Write([]byte("first-chunk|")) }()
	select {
	case <-rec.wrote:
	case <-time.After(5 * time.Second):
		_ = pw.Close()
		<-done
		t.Fatal("the proxy held the upstream body instead of streaming it")
	}
	for i, b := range rev.lastBytes {
		require.Equalf(t, byte(0), b, "password byte %d still live while the body streams", i)
	}
	_, err := pw.Write([]byte("second-chunk"))
	require.NoError(t, err)
	require.NoError(t, pw.Close())
	<-done
	assert.Equal(t, wantStatus, rec.Code)
	assert.Equal(t, "first-chunk|second-chunk", rec.Body.String())
}

func TestProxyStreamsUpstreamBody(t *testing.T) {
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	client, pw := pipeAgentClient(t, http.StatusMultiStatus)
	logger, _ := newCapturedLogger()
	h, err := NewDAVHandler(Config{
		Kind:          KindCalendar,
		MountPath:     "/dav-proxy/calendar",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
		Logger:        logger,
	})
	require.NoError(t, err)
	req := httptest.NewRequest("REPORT", "/dav-proxy/calendar/default/", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	assertStreamsUpstream(t, h, req, rev, pw, http.StatusMultiStatus)
}

func TestBlobProxyStreamsUpstreamBody(t *testing.T) {
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	client, pw := pipeAgentClient(t, http.StatusOK)
	logger, _ := newCapturedLogger()
	h, err := NewBlobHandler(BlobConfig{
		MountPath:     "/dav-proxy/blob",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
		Logger:        logger,
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/dav-proxy/blob/"+validSHA, nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	assertStreamsUpstream(t, h, req, rev, pw, http.StatusOK)
}

// TestProxiesAbortWhenUpstreamBodyBreaks: once the status line is out, a
// failed upstream read must break the transfer rather than end it
// cleanly, or a chunked response would look complete when it is short.
func TestProxiesAbortWhenUpstreamBodyBreaks(t *testing.T) {
	sid := uuid.New()
	sess := session.Session{ID: sid, OwnerEmail: "alice@example.org"}
	cases := []struct {
		name  string
		build func(*davclient.Client, PasswordRevealer) (http.Handler, error)
		req   *http.Request
	}{
		{
			name: "dav",
			build: func(c *davclient.Client, rev PasswordRevealer) (http.Handler, error) {
				return NewDAVHandler(Config{Kind: KindCalendar, MountPath: "/dav-proxy/calendar", Client: c, Sessions: rev, SessionGetter: staticSessionGetter})
			},
			req: httptest.NewRequest("REPORT", "/dav-proxy/calendar/default/", nil),
		},
		{
			name: "blob",
			build: func(c *davclient.Client, rev PasswordRevealer) (http.Handler, error) {
				return NewBlobHandler(BlobConfig{MountPath: "/dav-proxy/blob", Client: c, Sessions: rev, SessionGetter: staticSessionGetter})
			},
			req: httptest.NewRequest(http.MethodGet, "/dav-proxy/blob/"+validSHA, nil),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, pw := pipeAgentClient(t, http.StatusOK)
			h, err := tc.build(client, &fakeRevealer{sessionID: sid, ownerEmail: sess.OwnerEmail})
			require.NoError(t, err)
			go func() {
				_, _ = pw.Write([]byte("partial"))
				_ = pw.CloseWithError(errors.New("agent reset"))
			}()
			rec := httptest.NewRecorder()
			req := tc.req.WithContext(withSession(tc.req.Context(), sess))
			require.PanicsWithValue(t, http.ErrAbortHandler, func() { h.ServeHTTP(rec, req) })
			assert.Equal(t, http.StatusOK, rec.Code)
		})
	}
}
