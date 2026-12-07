// blob.go is the panel-side reverse proxy for the agent's draft blob
// store. The SPA's Compose flow hashes attachments client-side, asks
// the panel whether the agent already has each hash, and PUTs only
// the missing ones through this proxy.
//
// Inbound shape:
//
//	HEAD /dav-proxy/blob/<sha256>   -> presence check
//	GET  /dav-proxy/blob/<sha256>   -> blob bytes
//	PUT  /dav-proxy/blob/<sha256>   -> upload blob bytes
//
// All three forms map to /api/drafts/blob/<sha256> on the agent. The
// session middleware enforces the panel cookie; CSRF middleware gates
// the state-changing PUT. The proxy injects Basic auth from the
// session's IMAP password and never echoes the session, the upstream
// URL, or any agent error body back to the SPA -- failures collapse
// into stable problem URNs.
//
// Why a sibling file rather than another Kind on DAVHandler:
//   - The wire path on the agent (/api/drafts/blob/<sha>) is fixed
//     by D1 and does NOT carry a mailbox segment, so the mailbox
//     escaping the DAVHandler does has no role here.
//   - The supported method set is narrow (HEAD / GET / PUT) and the
//     SHA must be validated before forwarding so the agent never
//     sees a malformed segment that could land outside the blob root.
//   - Sharing the hop-by-hop strip + Basic injection + problem URN
//     helpers with dav.go keeps the security posture identical.
package proxy

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
)

// BlobConfig is the constructor bundle. Every field is required;
// NewBlobHandler returns an error rather than nil-defaulting so missing
// wiring surfaces at startup.
type BlobConfig struct {
	MountPath     string
	Client        *davclient.Client
	Sessions      PasswordRevealer
	SessionGetter SessionGetter
	Logger        *slog.Logger
	// MaxUploadBytes caps a PUT body. Zero means no cap, but the
	// caller is expected to set a sane value at wiring time so an
	// attacker cannot OOM the panel by streaming an unbounded body.
	MaxUploadBytes int64
}

// BlobHandler proxies /dav-proxy/blob/<sha> to the agent. Safe for
// concurrent use; the davclient + session service are both
// goroutine-safe and the handler holds no per-request state.
type BlobHandler struct {
	mountPath      string
	client         *davclient.Client
	sessions       PasswordRevealer
	getSess        SessionGetter
	logger         *slog.Logger
	maxUploadBytes int64
}

// defaultBlobMaxUpload bounds an unconfigured PUT body to a generous
// but finite size so a misconfigured deployment can still not be
// OOM'd. 26 MiB is well above the IMAP server's typical message
// limit (RFC 8551 §5.4 ~25 MB plus base64 overhead) so a legitimate
// attachment still fits.
const defaultBlobMaxUpload int64 = 26 << 20

// NewBlobHandler constructs a BlobHandler. Returns an error when any
// required field is missing.
func NewBlobHandler(c BlobConfig) (*BlobHandler, error) {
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
	maxBytes := c.MaxUploadBytes
	if maxBytes == 0 {
		maxBytes = defaultBlobMaxUpload
	}
	return &BlobHandler{
		mountPath:      strings.TrimRight(c.MountPath, "/"),
		client:         c.Client,
		sessions:       c.Sessions,
		getSess:        c.SessionGetter,
		logger:         logger,
		maxUploadBytes: maxBytes,
	}, nil
}

// problemBlobBadHash is the URN the SPA branches on when the caller
// hands the proxy a non-hex / wrong-length path segment. Distinct
// from the generic bad-request URN so the SPA does not surface a
// generic "bad request" toast on a malformed retry.
const problemBlobBadHash = "urn:phpanel:webmail:problem:blob-bad-hash"

// ServeHTTP implements the proxy. Restricted to HEAD / GET / PUT;
// any other method becomes 405 so the agent never sees DELETE / POST
// that it would not know how to answer anyway.
func (h *BlobHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodHead, http.MethodGet, http.MethodPut:
	default:
		w.Header().Set("Allow", "HEAD, GET, PUT")
		writeBlobProblem(w, http.StatusMethodNotAllowed, problemBadRequest, "method not allowed", "blob proxy supports HEAD, GET, PUT")
		return
	}

	escapedPath := r.URL.EscapedPath()
	if !h.isMountedPath(escapedPath) {
		writeBlobProblem(w, http.StatusNotFound, problemBadRequest, "not found", "request path is not under the blob proxy mount")
		return
	}

	tail := strings.TrimPrefix(escapedPath, h.mountPath)
	tail = strings.TrimPrefix(tail, "/")
	// The tail must be exactly the 64-char lowercase-hex SHA-256.
	// No subpath, no query, no slashes. Anything else is a malformed
	// caller and we reject without touching the agent.
	if !isValidSHA256Hex(tail) {
		writeBlobProblem(w, http.StatusBadRequest, problemBlobBadHash, "invalid blob hash", "blob path must be a lowercase-hex SHA-256 digest")
		return
	}

	sess, ok := h.getSess(r.Context())
	if !ok {
		writeBlobProblem(w, http.StatusUnauthorized, problemUnauthenticated, "unauthorized", "missing session")
		return
	}
	mailbox := strings.TrimSpace(sess.OwnerEmail)
	if mailbox == "" {
		writeBlobProblem(w, http.StatusUnauthorized, problemUnauthenticated, "unauthorized", "session has no mailbox identity")
		return
	}

	// PUT bodies are streamed-as-memory: we buffer once so the
	// password-bearing context can stay narrowly scoped inside the
	// reveal callback. MaxBytesReader caps the body so an attacker
	// cannot OOM the panel by streaming an unbounded upload.
	var body []byte
	if r.Method == http.MethodPut {
		limited := http.MaxBytesReader(w, r.Body, h.maxUploadBytes)
		buf, err := io.ReadAll(limited)
		if err != nil {
			h.logger.WarnContext(r.Context(), "blob proxy: read PUT body failed")
			writeBlobProblem(w, http.StatusRequestEntityTooLarge, problemBadRequest, "blob too large", "blob body exceeded the configured size cap")
			return
		}
		body = buf
	}

	agentPath := "/api/drafts/blob/" + tail

	upstreamHeader := scrubForBlobRequest(r.Header)
	// PUT bodies are opaque octet streams; if the caller did not
	// already set a Content-Type, force application/octet-stream so
	// the agent's blob writer does not invent one (and so a Save
	// referencing the hash later sees the same bytes the agent
	// stored).
	if r.Method == http.MethodPut && upstreamHeader.Get("Content-Type") == "" {
		upstreamHeader.Set("Content-Type", "application/octet-stream")
	}

	upstream, err := sendUpstream(r.Context(), h.sessions, h.client, sess.ID, mailbox, r.Method, agentPath, body, upstreamHeader)
	if errors.Is(err, errRevealPassword) {
		h.logger.WarnContext(r.Context(), "blob proxy: reveal session password failed")
		writeBlobProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "could not authenticate to agent")
		return
	}
	if err != nil {
		h.logger.WarnContext(r.Context(), "blob proxy: upstream request failed", "method", r.Method)
		writeBlobProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "agent blob request failed")
		return
	}
	defer upstream.Body.Close() //nolint:errcheck
	if shouldMapUpstreamProblem(upstream.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(upstream.Body, 512))
		h.logger.WarnContext(r.Context(), "blob proxy: upstream returned failure status", "method", r.Method, "status", upstream.StatusCode)
		writeBlobProblem(w, http.StatusBadGateway, problemUpstream, "upstream", "agent blob request failed")
		return
	}
	if err := relayUpstream(w, upstream, r.Method != http.MethodHead); err != nil {
		// The status line is already out, so only a broken transfer
		// tells the client the body is short.
		if r.Context().Err() == nil {
			h.logger.WarnContext(r.Context(), "blob proxy: relay upstream body failed", "method", r.Method)
		}
		panic(http.ErrAbortHandler)
	}
}

func (h *BlobHandler) isMountedPath(p string) bool {
	if p == h.mountPath {
		return true
	}
	return strings.HasPrefix(p, h.mountPath+"/")
}

// scrubForBlobRequest is like scrubForRequest but additionally drops
// any If-Match / If-None-Match the SPA might set: the agent's blob
// store is content-addressed, conditional headers have no meaning,
// and forwarding them would let a malicious caller probe for the
// presence of arbitrary hashes via differential responses.
func scrubForBlobRequest(in http.Header) http.Header {
	out := scrubForRequest(in)
	out.Del("If-Match")
	out.Del("If-None-Match")
	out.Del("If-Modified-Since")
	out.Del("If-Unmodified-Since")
	out.Del("If-Range")
	return out
}

// isValidSHA256Hex returns true for a 64-character lowercase hex
// string. Keeps the agent-path assembly free of any segment that
// would change the URL shape.
func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// writeBlobProblem mirrors DAVHandler.writeProblem so the blob proxy
// shares the same problem+json shape the rest of the SPA already
// branches on. Kept inline (rather than promoting a method on the
// DAVHandler) so the blob handler does not need to construct a
// DAVHandler just to emit an error.
func writeBlobProblem(w http.ResponseWriter, status int, ptype, title, detail string) {
	(&DAVHandler{}).writeProblem(w, status, ptype, title, detail)
}

// Compile-time guard: BlobHandler satisfies http.Handler so the
// router can Mount it directly.
var _ http.Handler = (*BlobHandler)(nil)
