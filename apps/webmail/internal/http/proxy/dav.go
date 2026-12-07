// Package proxy implements the Phase 6 DAV-over-panel reverse proxy.
//
// The panel exposes /dav-proxy/calendar/* and /dav-proxy/contacts/*
// behind the same session + CSRF middleware as the rest of the SPA.
// Each inbound request is translated into a same-named DAV verb against
// the tenant's agent at /dav/{calendar|contacts}/{url-escaped-mailbox}/...
//
// Three rules govern the implementation:
//
//  1. Mailbox and agent host come only from the authenticated session
//     and panel-side metadata. Client-supplied Authorization, Cookie,
//     Host, and X-Forwarded-* headers are dropped before the proxy
//     forwards anything upstream.
//  2. The session's IMAP password is decrypted into a request-scoped
//     []byte, handed to davclient, and zeroed once the agent request is
//     sent, before the response streams back.
//     It is never logged, never put on the error chain, never echoed in
//     a response body.
//  3. Upstream Set-Cookie, WWW-Authenticate, Proxy-Authenticate, and
//     hop-by-hop headers are stripped before the response reaches the
//     browser. Upstream URLs, paths, and query strings stay out of the
//     panel-visible problem responses.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/carddav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// Kind tags a DAVHandler instance as calendar- or contacts-facing. The
// value flows into both the inbound mount prefix and the outbound agent
// path so a single Handler does not silently serve the wrong tree.
type Kind string

const (
	KindCalendar Kind = "calendar"
	KindContacts Kind = "contacts"
)

// PasswordRevealer is the narrow capability the proxy needs from the
// session service: hand a request-scoped []byte to the callback and
// zero it once the callback returns.
type PasswordRevealer interface {
	WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error
}

// SessionGetter retrieves the authenticated session a prior
// SessionMiddleware stamped into the request context. Defined as a
// function type so the proxy package does not need to import the parent
// http package (which would re-introduce a cycle).
type SessionGetter func(ctx context.Context) (session.Session, bool)

// Config is the explicit collaborator bundle the constructor accepts.
// Every field is required; NewDAVHandler returns an error rather than
// nil-defaulting any of them so missing wiring surfaces at startup.
type Config struct {
	Kind          Kind
	MountPath     string
	Client        *davclient.Client
	Sessions      PasswordRevealer
	SessionGetter SessionGetter
	Logger        *slog.Logger
}

// DAVHandler is the http.Handler the router mounts at MountPath. It is
// safe for concurrent use; the davclient + session service are both
// goroutine-safe and the handler holds no per-request state.
type DAVHandler struct {
	kind      Kind
	mountPath string
	client    *davclient.Client
	sessions  PasswordRevealer
	getSess   SessionGetter
	logger    *slog.Logger
}

// NewDAVHandler constructs a DAVHandler. Returns an error when any
// required field is missing or the Kind is unsupported.
func NewDAVHandler(c Config) (*DAVHandler, error) {
	switch c.Kind {
	case KindCalendar, KindContacts:
	case "":
		return nil, errors.New("proxy: Kind is required")
	default:
		return nil, fmt.Errorf("proxy: unsupported Kind %q", c.Kind)
	}
	if c.MountPath == "" {
		return nil, errors.New("proxy: MountPath is required")
	}
	if c.Client == nil {
		return nil, errors.New("proxy: Client is required")
	}
	if c.Sessions == nil {
		return nil, errors.New("proxy: Sessions is required")
	}
	if c.SessionGetter == nil {
		return nil, errors.New("proxy: SessionGetter is required")
	}
	logger := c.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &DAVHandler{
		kind:      c.Kind,
		mountPath: strings.TrimRight(c.MountPath, "/"),
		client:    c.Client,
		sessions:  c.Sessions,
		getSess:   c.SessionGetter,
		logger:    logger,
	}, nil
}

// problem type URNs. Stable identifiers the SPA branches on without
// sniffing the HTTP status separately.
const (
	problemUnauthenticated = "urn:phpanel:webmail:problem:unauthenticated"
	problemUpstream        = "urn:phpanel:webmail:problem:dav-upstream"
	problemBadRequest      = "urn:phpanel:webmail:problem:bad-request"
)

// requestStripHeaders are stripped from the inbound request before
// forwarding. The list mirrors RFC 7230 §6.1 plus Cookie (cookies
// belong to the panel, not the agent), Forwarded, and the X-Forwarded-*
// family. Keys are stored in canonical-header form so map lookups
// against http.CanonicalHeaderKey match (note that "TE" canonicalises
// to "Te").
var requestStripHeaders = canonicalSet(
	"Authorization", // davclient sets Basic itself.
	"Cookie",
	"Forwarded",
	"Proxy-Authorization",
	"Proxy-Authenticate",
	"Proxy-Connection",
	"Connection",
	"Keep-Alive",
	"TE",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
	"Host",
	"X-Forwarded-For",
	"X-Forwarded-Host",
	"X-Forwarded-Proto",
	"X-Real-IP",
)

// responseStripHeaders never reach the browser. Set-Cookie, WWW-Auth,
// Proxy-Auth, and hop-by-hop are the spec's named list; Trailer +
// Transfer-Encoding also drop because net/http frames the relayed body
// itself.
var responseStripHeaders = canonicalSet(
	"Set-Cookie",
	"WWW-Authenticate",
	"Proxy-Authenticate",
	"Proxy-Connection",
	"Connection",
	"Keep-Alive",
	"TE",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
)

func canonicalSet(names ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(names))
	for _, n := range names {
		out[http.CanonicalHeaderKey(n)] = struct{}{}
	}
	return out
}

// ServeHTTP implements the proxy.
func (h *DAVHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	escapedPath := r.URL.EscapedPath()
	if !h.isMountedPath(escapedPath) {
		h.writeProblem(w, http.StatusNotFound, problemBadRequest, "not found", "request path is not under the DAV proxy mount")
		return
	}

	sess, ok := h.getSess(r.Context())
	if !ok {
		h.writeProblem(w, http.StatusUnauthorized, problemUnauthenticated, "unauthorized", "missing session")
		return
	}

	mailbox := strings.TrimSpace(sess.OwnerEmail)
	if mailbox == "" {
		h.writeProblem(w, http.StatusUnauthorized, problemUnauthenticated, "unauthorized", "session has no mailbox identity")
		return
	}

	tail := strings.TrimPrefix(escapedPath, h.mountPath)
	if tail == "" {
		tail = "/"
	}
	if !strings.HasPrefix(tail, "/") {
		tail = "/" + tail
	}

	// Buffer the request body up front so the password lives only
	// inside the davclient.Do call. The buffer is capped at the limits
	// the direct CalDAV/CardDAV mounts enforce, so a session cannot
	// stream an unbounded body into memory.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxRequestBody(r.Method)))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			if r.ProtoMajor == 1 {
				// Wrapped writers hide MaxBytesReader's connection-close hook.
				// Stop both connection reuse and net/http's post-handler body
				// drain, which would wait on a client that pauses its upload.
				w.Header().Set("Connection", "close")
				deadlineErr := http.NewResponseController(w).SetReadDeadline(time.Now())
				if deadlineErr != nil && !errors.Is(deadlineErr, http.ErrNotSupported) {
					h.logger.WarnContext(r.Context(), "dav proxy: stop request body reads failed", "kind", string(h.kind))
				}
			}
			h.writeProblem(w, http.StatusRequestEntityTooLarge, problemBadRequest, "request too large", "DAV request body exceeds the size limit")
			return
		}
		h.logger.WarnContext(r.Context(), "dav proxy: read request body failed", "kind", string(h.kind))
		h.writeProblem(w, http.StatusBadRequest, problemBadRequest, "bad request", "could not read request body")
		return
	}

	// Build the outbound path with the mailbox strictly URL-escaped so
	// every character outside RFC 3986 "unreserved" is percent-encoded.
	// Go's url.PathEscape leaves '+' and several sub-delims untouched,
	// which would land at the agent as a literal '+' / '@' / etc. and
	// muddle any chi route matcher that expects %XX. Tightening here
	// keeps the wire path unambiguous.
	agentPath := "/dav/" + string(h.kind) + "/" + escapeMailboxSegment(mailbox) + tail
	if r.URL.RawQuery != "" {
		agentPath += "?" + r.URL.RawQuery
	}

	upstreamHeader := scrubForRequest(r.Header)

	upstream, err := sendUpstream(r.Context(), h.sessions, h.client, sess.ID, mailbox, r.Method, agentPath, body, upstreamHeader)
	if errors.Is(err, errRevealPassword) {
		h.logger.WarnContext(r.Context(), "dav proxy: reveal session password failed", "kind", string(h.kind))
		h.writeProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "could not authenticate to agent")
		return
	}
	if err != nil {
		h.logger.WarnContext(r.Context(), "dav proxy: upstream request failed", "kind", string(h.kind), "method", r.Method)
		h.writeProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "agent DAV request failed")
		return
	}
	defer upstream.Body.Close() //nolint:errcheck
	if shouldMapUpstreamProblem(upstream.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(upstream.Body, 512))
		h.logger.WarnContext(r.Context(), "dav proxy: upstream returned failure status", "kind", string(h.kind), "method", r.Method, "status", upstream.StatusCode)
		h.writeProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "agent DAV request failed")
		return
	}
	if err := relayUpstream(w, upstream, true); err != nil {
		// The status line is already out, so only a broken transfer
		// tells the client the body is short.
		if r.Context().Err() == nil {
			h.logger.WarnContext(r.Context(), "dav proxy: relay upstream body failed", "kind", string(h.kind), "method", r.Method)
		}
		panic(http.ErrAbortHandler)
	}
}

// errRevealPassword marks a failure to reveal the session password, as
// opposed to a failed agent request.
var errRevealPassword = errors.New("proxy: reveal session password")

// sendUpstream issues one agent request under the session's revealed
// password and returns the response for the caller to relay and close.
// The password slice is zeroed before it returns: only the request
// needed it, and the request has been sent.
func sendUpstream(ctx context.Context, sessions PasswordRevealer, client *davclient.Client, sessionID uuid.UUID, mailbox, method, path string, body []byte, header http.Header) (*http.Response, error) {
	var (
		resp  *http.Response
		doErr error
	)
	err := sessions.WithRevealedPassword(ctx, sessionID, func(_ session.Session, pw []byte) error {
		credCtx := davclient.ContextWithCredential(ctx, davclient.Credential{
			Mailbox:       mailbox,
			PasswordBytes: pw,
		})
		var reader io.Reader
		if len(body) > 0 {
			reader = bytes.NewReader(body)
		}
		resp, doErr = client.Do(credCtx, method, path, reader, header) //nolint:bodyclose // returned to the caller, which closes it
		return nil
	})
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("%w: %w", errRevealPassword, err)
	}
	return resp, doErr
}

// relayUpstream copies the scrubbed upstream status and headers to w,
// then streams the body when writeBody is set. Streaming keeps the proxy
// at one copy buffer per request whatever the agent returns; the
// davclient request timeout still bounds the whole exchange.
func relayUpstream(w http.ResponseWriter, resp *http.Response, writeBody bool) error {
	dropConnListed := connectionListedNames(resp.Header)
	for k, vs := range resp.Header {
		canon := http.CanonicalHeaderKey(k)
		if _, drop := responseStripHeaders[canon]; drop {
			continue
		}
		if _, drop := dropConnListed[canon]; drop {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if !writeBody {
		return nil
	}
	_, err := io.Copy(w, resp.Body)
	return err
}

// maxRequestBody returns the body cap for method: one calendar or
// contact object for PUT, otherwise the XML request limit the direct
// DAV mounts apply to PROPFIND, REPORT, and the other verbs.
func (h *DAVHandler) maxRequestBody(method string) int64 {
	switch {
	case method == http.MethodPut && h.kind == KindCalendar:
		return caldav.MaxRawICalBytes
	case method == http.MethodPut:
		return carddav.MaxRawVCardBytes
	case h.kind == KindCalendar:
		return caldav.MaxXMLRequestBytes
	default:
		return carddav.MaxXMLRequestBytes
	}
}

func (h *DAVHandler) isMountedPath(p string) bool {
	if p == h.mountPath {
		return true
	}
	return strings.HasPrefix(p, h.mountPath+"/")
}

// scrubForRequest returns a copy of in with the spec-defined strip set
// removed and any header listed in Connection: also dropped (per RFC
// 7230 §6.1). The original header is left untouched.
func scrubForRequest(in http.Header) http.Header {
	out := make(http.Header, len(in))
	dropConnListed := connectionListedNames(in)
	for k, vs := range in {
		if dropRequestHeader(k, dropConnListed) {
			continue
		}
		for _, v := range vs {
			out.Add(k, v)
		}
	}
	return out
}

func dropRequestHeader(name string, connectionListed map[string]struct{}) bool {
	canon := http.CanonicalHeaderKey(name)
	if _, drop := requestStripHeaders[canon]; drop {
		return true
	}
	if canon == "X-Forwarded" || strings.HasPrefix(canon, "X-Forwarded-") {
		return true
	}
	_, drop := connectionListed[canon]
	return drop
}

func shouldMapUpstreamProblem(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status >= http.StatusInternalServerError
}

// connectionListedNames returns the canonicalised set of header names
// listed in the request or response Connection header (RFC 7230 §6.1):
// those headers are themselves hop-by-hop and must not propagate.
func connectionListedNames(h http.Header) map[string]struct{} {
	out := map[string]struct{}{}
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			out[http.CanonicalHeaderKey(name)] = struct{}{}
		}
	}
	return out
}

// escapeMailboxSegment percent-encodes every byte outside the RFC 3986
// unreserved set (ALPHA / DIGIT / '-' / '.' / '_' / '~'). It is stricter
// than url.PathEscape, which leaves sub-delims (including '+', '@',
// '!', '$', '&', etc.) alone. The agent's mailbox routing trusts the
// canonical %XX form and would otherwise see ambiguous segments.
func escapeMailboxSegment(s string) string {
	const upperHex = "0123456789ABCDEF"
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z',
			'A' <= c && c <= 'Z',
			'0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b = append(b, c)
		default:
			b = append(b, '%', upperHex[c>>4], upperHex[c&0x0F])
		}
	}
	return string(b)
}

// writeProblem emits an RFC 7807 problem+json body. Kept inline (rather
// than importing the parent http package's helper) so the proxy can
// shape its own problem URNs without dragging in the rpc envelope.
func (h *DAVHandler) writeProblem(w http.ResponseWriter, status int, ptype, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	body := struct {
		Type   string `json:"type"`
		Title  string `json:"title"`
		Status int    `json:"status"`
		Detail string `json:"detail,omitempty"`
	}{Type: ptype, Title: title, Status: status, Detail: detail}
	_ = json.NewEncoder(w).Encode(body)
}

// sessionCtxKey is the context key tests use to stamp a session into
// the request context. Production wires a SessionGetter that reads the
// http package's own ctxSession key, so this key is only consulted by
// tests in this package.
type sessionCtxKey struct{}
