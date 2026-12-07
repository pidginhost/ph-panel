package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/carddav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/pkg/metrics"
)

// lazyBody yields size bytes without allocating them and counts how
// many the handler pulled.
type lazyBody struct {
	size int64
	read int64
}

func (b *lazyBody) Read(p []byte) (int, error) {
	if b.read >= b.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if rest := b.size - b.read; n > rest {
		n = rest
	}
	for i := range p[:n] {
		p[i] = 'a'
	}
	b.read += n
	return int(n), nil
}

// TestProxyCapsRequestBodies holds the same-origin DAV proxy to the
// body limits of the direct CalDAV/CardDAV mounts. It used to buffer
// the whole body in memory, so any signed-in session could stream an
// arbitrarily large request into the webmail process.
func TestProxyCapsRequestBodies(t *testing.T) {
	cases := []struct {
		name   string
		kind   Kind
		method string
		limit  int64
	}{
		{"calendar object", KindCalendar, http.MethodPut, caldav.MaxRawICalBytes},
		{"contacts object", KindContacts, http.MethodPut, carddav.MaxRawVCardBytes},
		{"calendar report", KindCalendar, "REPORT", caldav.MaxXMLRequestBytes},
		{"contacts propfind", KindContacts, "PROPFIND", carddav.MaxXMLRequestBytes},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sid := uuid.New()
			rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
			up := newUpstream(t, recordedResponse{status: http.StatusCreated})
			logger, _ := newCapturedLogger()
			h := newHandler(t, c.kind, rev, up.server.URL, logger)
			send := func(body *lazyBody) *httptest.ResponseRecorder {
				req := httptest.NewRequest(c.method, "/dav-proxy/"+string(c.kind)+"/default/item", body)
				req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec
			}

			atLimit := &lazyBody{size: c.limit}
			rec := send(atLimit)
			assert.Equal(t, http.StatusCreated, rec.Code, "a body at the limit must be forwarded")
			reqs := up.requests()
			require.Equal(t, 1, len(reqs))
			assert.Equal(t, int(c.limit), len(reqs[0].body))

			huge := &lazyBody{size: c.limit + 64<<20}
			rec = send(huge)
			assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			assert.Equal(t, 1, len(up.requests()), "an oversized body must not reach the agent")
			assert.LessOrEqual(t, huge.read, c.limit+4096, "the proxy kept reading past the limit")
		})
	}
}

// A client that stops uploading after crossing the cap must receive 413
// without finishing its body, including through the production metrics wrapper.
func TestProxyRejectsOversizedStreamBeforeEOF(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("chunked=%t", chunked), func(t *testing.T) {
			sid := uuid.New()
			rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
			up := newUpstream(t, recordedResponse{status: http.StatusCreated})
			logger, _ := newCapturedLogger()
			h := metrics.HTTPMiddleware(newHandler(t, KindCalendar, rev, up.server.URL, logger))
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				r = r.WithContext(withSession(r.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
				h.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conn.Close()) })
			require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))

			const limit = caldav.MaxRawICalBytes
			_, err = fmt.Fprint(conn, "PUT /dav-proxy/calendar/default/item.ics HTTP/1.1\r\nHost: example.org\r\n")
			require.NoError(t, err)
			if chunked {
				_, err = fmt.Fprintf(conn, "Transfer-Encoding: chunked\r\n\r\n%x\r\n", limit+1)
			} else {
				_, err = fmt.Fprintf(conn, "Content-Length: %d\r\n\r\n", limit+2)
			}
			require.NoError(t, err)
			_, err = io.CopyN(conn, &lazyBody{size: limit + 1}, limit+1)
			require.NoError(t, err)
			if chunked {
				_, err = fmt.Fprint(conn, "\r\n")
				require.NoError(t, err)
			}
			// Leave one byte or the terminating chunk unsent.
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err, "the size rejection must not wait for the rest of the upload")
			t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
			assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
			assert.True(t, resp.Close, "an oversized HTTP/1 upload must close the connection")
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Contains(t, string(body), problemBadRequest)
			var extra [1]byte
			_, err = conn.Read(extra[:])
			assert.ErrorIs(t, err, io.EOF, "the rejected upload must not keep the connection open")
			<-done
			assert.False(t, rev.lastCallSeen, "reject before revealing credentials")
			assert.Empty(t, up.requests(), "reject before contacting the agent")
		})
	}
}
