package caldav

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	dav "github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/tlsutil"
)

// AgentBackend implements wcaldav.Backend by forwarding every verb to
// the tenant agent's DAV daemon. It replaced the retired Phase 4
// Postgres-backed Backend while preserving the same wcaldav.Backend
// contract for the handler.
//
// All wcaldav.Backend verbs are live: discovery (principal +
// home-set), calendar-collection verbs (ListCalendars, GetCalendar,
// CreateCalendar), object-level CRUD (GetCalendarObject,
// PutCalendarObject, DeleteCalendarObject), and the calendar-query
// verbs (ListCalendarObjects, QueryCalendarObjects) all forward to
// the agent's DAV daemon over wcaldav.Client / a.httpClient.
type AgentBackend struct {
	endpoint   string       // agent base URL, e.g. "https://agent.test:8843"
	prefix     string       // panel-side route prefix, e.g. "/dav/calendar"
	httpClient *http.Client // shared transport for outbound DAV verbs
}

// AgentBackendOption customises the AgentBackend constructor.
type AgentBackendOption func(*agentBackendOptions)

type agentBackendOptions struct {
	httpClient    *http.Client
	insecureTLS   bool
	rootCAFile    string
	tlsServerName string
	timeout       time.Duration
}

// WithAgentHTTPClient overrides the *http.Client used for outbound
// DAV calls. Tests use this to point the backend at httptest.Server.
// The supplied client is used as-is; the backend does not rewrap it.
func WithAgentHTTPClient(c *http.Client) AgentBackendOption {
	return func(o *agentBackendOptions) {
		o.httpClient = c
	}
}

// WithAgentInsecureTLS toggles TLS certificate verification on the
// default http client. Production turns this on only during the
// bootstrap window when the agent ships a self-signed cert; it must
// flip back off once ACME issues a real cert. Ignored when
// WithAgentHTTPClient supplied a custom client.
func WithAgentInsecureTLS(insecure bool) AgentBackendOption {
	return func(o *agentBackendOptions) {
		o.insecureTLS = insecure
	}
}

// WithAgentRootCAFile verifies the agent DAV certificate against a PEM bundle
// instead of the system roots. Empty uses the system roots. Ignored when
// WithAgentHTTPClient supplied a custom client.
func WithAgentRootCAFile(file string) AgentBackendOption {
	return func(o *agentBackendOptions) {
		o.rootCAFile = file
	}
}

// WithAgentTLSServerName verifies the agent DAV cert against this name
// instead of the endpoint host. Set it to the host FQDN so an IP-dialed
// bare-VM verifies the managed cert's DNS SAN without disabling
// verification. Empty verifies against the endpoint host. Ignored when
// WithAgentHTTPClient supplied a custom client.
func WithAgentTLSServerName(name string) AgentBackendOption {
	return func(o *agentBackendOptions) {
		o.tlsServerName = name
	}
}

// WithAgentRequestTimeout caps each outbound DAV verb against the
// agent. 30s default; tests use a short timeout. Ignored when
// WithAgentHTTPClient supplied a custom client.
func WithAgentRequestTimeout(d time.Duration) AgentBackendOption {
	return func(o *agentBackendOptions) {
		if d <= 0 {
			return
		}
		o.timeout = d
	}
}

// Compile-time guard.
var _ wcaldav.Backend = (*AgentBackend)(nil)

// NewAgentBackend constructs the agent-locality CalDAV backend.
// endpoint is the agent's tenant-facing DAV URL (scheme://host:port,
// no path / query). prefix is the panel-side route the wcaldav
// handler is mounted at (e.g. "/dav/calendar"). Both are required.
//
// Use WithAgentHTTPClient in tests to swap the outbound transport for
// an httptest.Server-backed client; production code relies on the
// default http.Client + WithAgentInsecureTLS / WithAgentRequestTimeout.
func NewAgentBackend(endpoint, prefix string, opts ...AgentBackendOption) (*AgentBackend, error) {
	endpoint, err := normalizeAgentEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimRight(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		prefix = "/dav/calendar"
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	options := agentBackendOptions{timeout: 30 * time.Second}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	client := options.httpClient
	if client == nil {
		pool, caErr := tlsutil.LoadRootCAs(options.rootCAFile)
		if caErr != nil {
			return nil, caErr
		}
		client = &http.Client{
			Timeout: options.timeout,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    pool,
					ServerName: options.tlsServerName,
					// #nosec G402 -- InsecureTLS is an explicit operator-opt-in
					// dev/bootstrap flag (defaults false). Prefer WithAgentRootCAFile.
					InsecureSkipVerify: options.insecureTLS,
				},
			},
		}
	}
	return &AgentBackend{
		endpoint:   endpoint,
		prefix:     prefix,
		httpClient: client,
	}, nil
}

func normalizeAgentEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("caldav: agent endpoint is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("caldav: agent endpoint must be a valid absolute http(s) URL")
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("caldav: agent endpoint must be an absolute http(s) URL")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("caldav: agent endpoint must use http or https")
	}
	if u.User != nil {
		return "", errors.New("caldav: agent endpoint must not include userinfo")
	}
	if strings.Trim(u.EscapedPath(), "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("caldav: agent endpoint must not include path, query, or fragment")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// CurrentUserPrincipal returns the panel-format principal URL for
// the authenticated account. The wcaldav handler advertises this in
// every PROPFIND so the path scheme has to match what the Phase 4
// backend uses (`/dav/calendar/a_<UUID>/`) -- otherwise the SPA
// or external DAV client would see a different URL space depending
// on locality.
func (a *AgentBackend) CurrentUserPrincipal(ctx context.Context) (string, error) {
	accountID, _, ok := AccountFromContext(ctx)
	if !ok {
		return "", errAuthMissing
	}
	return a.panelPrincipalPath(accountID), nil
}

// CalendarHomeSetPath returns the panel-format calendar-home URL.
// Same rationale as CurrentUserPrincipal: keep the public URL space
// stable after the agent backend replaced the panel backend.
func (a *AgentBackend) CalendarHomeSetPath(ctx context.Context) (string, error) {
	accountID, _, ok := AccountFromContext(ctx)
	if !ok {
		return "", errAuthMissing
	}
	return a.panelCalendarHomePath(accountID), nil
}

func (a *AgentBackend) panelPrincipalPath(accountID uuid.UUID) string {
	return path.Join(a.prefix, "a_"+accountID.String()) + "/"
}

func (a *AgentBackend) panelCalendarHomePath(accountID uuid.UUID) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "calendars") + "/"
}

// agentMailboxRoot returns the agent-side calendar-home root for the
// given mailbox as a *logical* path: the mailbox segment is the raw
// address (e.g. "alice+work@example.org"), not its percent-encoded
// form. wcaldav.Client.NewRequest hands the path to url.URL.Path and
// re-escapes during String() at request time, so pre-encoding here
// would produce a double-encoded "%2540" wire URL. The DAV-over-panel
// proxy (internal/http/proxy/dav.go) has its own escaping helper for
// the cases where it builds an outbound URL string manually.
func (a *AgentBackend) agentMailboxRoot(mailbox string) string {
	return a.prefix + "/" + mailbox + "/"
}

// ----- Path translation -----
//
// AgentBackend works in logical paths -- the mailbox segment is the
// raw address ("alice+work@example.org"), not its percent-encoded
// form. Outbound DAV verbs go through wcaldav.Client, whose
// internal.ResolveHref stuffs the path into url.URL.Path and re-
// escapes during request marshalling: pre-encoding here would
// produce "%2540" on the wire. Multistatus responses come back
// through url.Parse, which decodes the segment, so the comparison
// also uses the logical form.
//
// The DAV-over-panel reverse proxy (internal/http/proxy/dav.go) has
// its own escape helper because it builds the outbound URL string
// directly without going through wcaldav.Client.

// panelCalendarPath assembles the panel-format URL for a calendar.
// Mirrors the retired panel backend shape so the public URL space is
// stable after the agent backend replaced it.
func (a *AgentBackend) panelCalendarPath(accountID uuid.UUID, slug string) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "calendars", slug) + "/"
}

// parsePanelCalendarPath decodes a panel-format calendar URL into the
// authenticated account id and slug. Bad input surfaces as
// davNotFound("calendar"), mirroring Backend.parseCalendarPath so a
// probe cannot tell "exists" from "malformed".
func (a *AgentBackend) parsePanelCalendarPath(urlPath string) (uuid.UUID, string, error) {
	prefix := a.prefix + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return uuid.Nil, "", davNotFound("calendar")
	}
	clean := strings.TrimPrefix(urlPath, prefix)
	clean = strings.TrimSuffix(clean, "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 3 {
		return uuid.Nil, "", davNotFound("calendar")
	}
	if !strings.HasPrefix(parts[0], "a_") {
		return uuid.Nil, "", davNotFound("calendar")
	}
	accountID, err := uuid.Parse(strings.TrimPrefix(parts[0], "a_"))
	if err != nil {
		return uuid.Nil, "", davNotFound("calendar")
	}
	if parts[1] != "calendars" {
		return uuid.Nil, "", davNotFound("calendar")
	}
	slug := parts[2]
	if !ValidSlug(slug) {
		return uuid.Nil, "", davNotFound("calendar")
	}
	return accountID, slug, nil
}

// parseAgentCalendarPath plucks the slug back out of an agent-format
// calendar URL the wcaldav.Client returned in a multistatus body.
// The href in the response has been through url.Parse so its Path is
// already %-decoded -- the comparison uses the raw mailbox string,
// not the percent-encoded segment. Mailbox mismatch or anything
// outside the expected shape is treated as a parse error so the
// caller can drop the row rather than propagating an
// attacker-controlled path back into the panel URL space.
func (a *AgentBackend) parseAgentCalendarPath(mailbox, urlPath string) (string, error) {
	prefix := a.prefix + "/" + mailbox + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return "", fmt.Errorf("caldav/agent: response path %q outside mailbox scope", urlPath)
	}
	rest := strings.TrimPrefix(urlPath, prefix)
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" || strings.Contains(rest, "/") {
		return "", fmt.Errorf("caldav/agent: response path %q is not a single-segment slug", urlPath)
	}
	if !ValidSlug(rest) {
		return "", fmt.Errorf("caldav/agent: response slug %q is not a valid slug", rest)
	}
	return rest, nil
}

// parseAgentResourcePath plucks the (slug, resource) pair back out of
// an agent-format resource URL the wcaldav.Client returned in a
// multistatus body (one entry per row in a REPORT calendar-query).
// Mirrors parseAgentCalendarPath: mailbox mismatch, malformed slug,
// or anything outside the expected two-segment shape is treated as a
// parse error so the caller can drop the row rather than propagating
// an attacker-controlled path into the panel URL space.
func (a *AgentBackend) parseAgentResourcePath(mailbox, urlPath string) (string, string, error) {
	prefix := a.prefix + "/" + mailbox + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return "", "", fmt.Errorf("caldav/agent: response path %q outside mailbox scope", urlPath)
	}
	rest := strings.TrimPrefix(urlPath, prefix)
	// Resource hrefs are not collection URLs and must not end in '/'.
	if rest == "" || strings.HasSuffix(rest, "/") {
		return "", "", fmt.Errorf("caldav/agent: response path %q is not a resource", urlPath)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("caldav/agent: response path %q is not <slug>/<resource>", urlPath)
	}
	slug, resource := parts[0], parts[1]
	if !ValidSlug(slug) {
		return "", "", fmt.Errorf("caldav/agent: response slug %q is not a valid slug", slug)
	}
	if !ValidResourceName(resource) {
		return "", "", fmt.Errorf("caldav/agent: response resource %q is not a valid resource name", resource)
	}
	return slug, resource, nil
}

// ----- Outbound HTTP plumbing -----

// basicAuthHTTPClient wraps a base dav.HTTPClient and injects HTTP
// Basic auth on every outbound request. Constructed per call so the
// credential lifetime stays scoped to one DAV verb; the AuthMiddleware
// zeros the password []byte after the request returns and the adapter
// must not outlive that window.
type basicAuthHTTPClient struct {
	base     dav.HTTPClient
	mailbox  string
	password []byte
}

func (b *basicAuthHTTPClient) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", basicAuthHeaderBytes(b.mailbox, b.password))
	return b.base.Do(req)
}

func basicAuthHeaderBytes(mailbox string, password []byte) string {
	user := []byte(mailbox)
	scratch := make([]byte, 0, len(user)+1+len(password))
	scratch = append(scratch, user...)
	scratch = append(scratch, ':')
	scratch = append(scratch, password...)
	encoded := base64.StdEncoding.EncodeToString(scratch)
	for i := range scratch {
		scratch[i] = 0
	}
	return "Basic " + encoded
}

// newAgentClient builds a per-request wcaldav.Client that points at
// the agent endpoint and carries the verified mailbox credential. The
// password slice is owned by the AuthMiddleware: callers must finish
// every DAV verb before ServeHTTP unwinds so the slice is still live.
func (a *AgentBackend) newAgentClient(ctx context.Context) (*wcaldav.Client, string, error) {
	_, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, "", errAuthMissing
	}
	password, ok := CredentialFromContext(ctx)
	if !ok {
		return nil, "", errAuthMissing
	}
	authClient := &basicAuthHTTPClient{
		base:     a.httpClient,
		mailbox:  ownerEmail,
		password: password,
	}
	client, err := wcaldav.NewClient(authClient, a.endpoint)
	if err != nil {
		return nil, "", fmt.Errorf("caldav/agent: build client: %w", err)
	}
	return client, ownerEmail, nil
}

func agentRequestFailed(action string, err error) error {
	return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("caldav/agent: %s: %w", action, redactAgentError(err)))
}

func redactAgentError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s %s: %w", urlErr.Op, redactAgentURL(urlErr.URL), urlErr.Err)
	}
	return errors.New("upstream DAV request failed")
}

func redactAgentURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "<redacted>"
	}
	return u.Scheme + "://" + u.Host + "/<redacted>"
}

// ----- ListCalendars + GetCalendar -----

// ListCalendars forwards the calendar-home PROPFIND to the agent's
// DAV daemon and translates each returned calendar path from agent
// format (`/dav/calendar/<mailbox>/<slug>/`) back to panel format
// (`/dav/calendar/a_<UUID>/calendars/<slug>/`). Calendars whose path
// does not match the authenticated mailbox or whose slug fails the
// panel-side validator are dropped silently so a malformed agent
// response cannot leak hrefs into the panel URL space.
func (a *AgentBackend) ListCalendars(ctx context.Context) ([]wcaldav.Calendar, error) {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	home := a.agentMailboxRoot(ownerEmail)
	cals, err := client.FindCalendars(ctx, home)
	if err != nil {
		return nil, agentRequestFailed("list calendars", err)
	}
	out := make([]wcaldav.Calendar, 0, len(cals))
	for _, c := range cals {
		slug, perr := a.parseAgentCalendarPath(ownerEmail, c.Path)
		if perr != nil {
			continue
		}
		translated := c
		translated.Path = a.panelCalendarPath(accountID, slug)
		out = append(out, translated)
	}
	return out, nil
}

// GetCalendar forwards a calendar-collection PROPFIND to the agent.
// The wcaldav.Client API does not expose a depth-0 PROPFIND on a
// specific calendar, so we route through FindCalendars on the
// mailbox home and pick the entry whose slug matches the panel path.
// Cross-account paths surface as 404 so a probe cannot enumerate
// other tenants by guessing UUIDs.
func (a *AgentBackend) GetCalendar(ctx context.Context, urlPath string) (*wcaldav.Calendar, error) {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelCalendarPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("calendar")
	}
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	home := a.agentMailboxRoot(ownerEmail)
	cals, err := client.FindCalendars(ctx, home)
	if err != nil {
		return nil, agentRequestFailed("get calendar", err)
	}
	for _, c := range cals {
		gotSlug, perr := a.parseAgentCalendarPath(ownerEmail, c.Path)
		if perr != nil || gotSlug != slug {
			continue
		}
		translated := c
		translated.Path = a.panelCalendarPath(accountID, slug)
		return &translated, nil
	}
	return nil, davNotFound("calendar")
}

// ----- Resource-level path translation -----

// panelResourcePath assembles the panel-format URL for one event
// resource. Mirrors the retired panel backend shape so the public URL
// space is stable after the agent backend replaced it.
func (a *AgentBackend) panelResourcePath(accountID uuid.UUID, slug, resource string) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "calendars", slug, resource)
}

// parsePanelResourcePath decodes a panel-format resource URL into the
// authenticated account id, calendar slug, and resource name. Bad
// input surfaces as davNotFound("event") so a probe cannot
// distinguish "exists" from "malformed".
func (a *AgentBackend) parsePanelResourcePath(urlPath string) (uuid.UUID, string, string, error) {
	prefix := a.prefix + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return uuid.Nil, "", "", davNotFound("event")
	}
	clean := strings.TrimPrefix(urlPath, prefix)
	clean = strings.TrimSuffix(clean, "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 4 {
		return uuid.Nil, "", "", davNotFound("event")
	}
	if !strings.HasPrefix(parts[0], "a_") {
		return uuid.Nil, "", "", davNotFound("event")
	}
	accountID, err := uuid.Parse(strings.TrimPrefix(parts[0], "a_"))
	if err != nil {
		return uuid.Nil, "", "", davNotFound("event")
	}
	if parts[1] != "calendars" {
		return uuid.Nil, "", "", davNotFound("event")
	}
	slug := parts[2]
	if !ValidSlug(slug) {
		return uuid.Nil, "", "", davNotFound("event")
	}
	name := parts[3]
	if !ValidResourceName(name) {
		return uuid.Nil, "", "", davNotFound("event")
	}
	return accountID, slug, name, nil
}

// agentCalendarCollectionPath builds the agent-side calendar
// collection URL (`/dav/calendar/<mailbox>/<slug>/`) for a given
// mailbox + slug pair. Same logical-path reasoning as
// agentMailboxRoot: the mailbox segment is the raw address and gets
// re-escaped at request marshalling time.
func (a *AgentBackend) agentCalendarCollectionPath(mailbox, slug string) string {
	return a.prefix + "/" + mailbox + "/" + slug + "/"
}

// agentResourcePath builds the agent-side resource URL
// (`/dav/calendar/<mailbox>/<slug>/<resource>`).
func (a *AgentBackend) agentResourcePath(mailbox, slug, resource string) string {
	return a.prefix + "/" + mailbox + "/" + slug + "/" + resource
}

// ServeFreeBusyReport forwards an RFC 4791 free-busy-query REPORT to
// the agent's calendar collection. go-webdav does not parse this
// REPORT type, so the agent-locality HTTP handler intercepts it before
// wcaldav.Handler rejects the request and hands the raw XML body here.
func (a *AgentBackend) ServeFreeBusyReport(rw http.ResponseWriter, r *http.Request, body []byte) {
	accountID, ownerEmail, ok := AccountFromContext(r.Context())
	if !ok {
		writeUnauthorized(rw)
		return
	}
	password, ok := CredentialFromContext(r.Context())
	if !ok {
		writeUnauthorized(rw)
		return
	}
	pathAcc, slug, err := a.parsePanelCalendarPath(r.URL.Path)
	if err != nil || pathAcc != accountID {
		http.Error(rw, "Not Found", http.StatusNotFound)
		return
	}
	headers := freeBusyForwardHeaders(r.Header)
	resp, err := a.doAgentRequest(r.Context(), ownerEmail, password, "REPORT", a.agentCalendarCollectionPath(ownerEmail, slug), bytes.NewReader(body), headers)
	if err != nil {
		writeDAVHTTPError(rw, agentRequestFailed("free-busy report", err))
		return
	}
	if resp.StatusCode/100 != 2 {
		writeDAVHTTPError(rw, statusToAgentError("free-busy report", "calendar", resp))
		return
	}
	defer func() { _ = resp.Body.Close() }()
	copyFreeBusyResponseHeaders(rw.Header(), resp.Header)
	rw.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(rw, resp.Body)
}

func freeBusyForwardHeaders(in http.Header) http.Header {
	out := http.Header{}
	for _, name := range []string{"Accept", "Content-Type", "Depth", "Prefer", "User-Agent"} {
		for _, value := range in.Values(name) {
			out.Add(name, value)
		}
	}
	if out.Get("Content-Type") == "" {
		out.Set("Content-Type", "application/xml; charset=utf-8")
	}
	return out
}

func copyFreeBusyResponseHeaders(dst, src http.Header) {
	for _, name := range []string{"Cache-Control", "Content-Type", "ETag", "Expires", "Last-Modified", "Vary"} {
		for _, value := range src.Values(name) {
			dst.Add(name, value)
		}
	}
}

func writeDAVHTTPError(rw http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if parsed, ok := extractHTTPStatus(err); ok {
		code = parsed
	}
	http.Error(rw, http.StatusText(code), code)
}

// ----- Outbound HTTP helpers for object-level verbs -----

// doAgentRequest authenticates, runs req against the agent, and
// returns the response. The caller owns the body lifecycle. On
// transport error the returned error is redacted; the caller decides
// whether to map the resp.StatusCode into a DAV error.
func (a *AgentBackend) doAgentRequest(ctx context.Context, mailbox string, password []byte, method, agentPath string, body io.Reader, headers http.Header) (*http.Response, error) {
	target, err := a.agentRequestTarget(agentPath)
	if err != nil {
		return nil, fmt.Errorf("build %s target: %w", method, err)
	}
	// #nosec G704 -- target is built from a.endpoint (operator-supplied via
	// WEBMAIL_AGENT_DAV_URL and validated at config load + AgentBackend
	// construction: scheme http(s), no userinfo, no path/query/fragment) and a
	// panel-derived agentPath (constructed from authenticated AccountFromContext
	// and escaped via escapeMailboxSegment / known-safe slug + resource name).
	// No request-body bytes flow into the URL.
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("build %s request: %w", method, redactAgentError(err))
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", basicAuthHeaderBytes(mailbox, password))
	// #nosec G704 -- see above; target host pinned to the agent endpoint.
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agent %s: %w", method, redactAgentError(err))
	}
	return resp, nil
}

func (a *AgentBackend) agentRequestTarget(agentPath string) (string, error) {
	if agentPath == "" || !strings.HasPrefix(agentPath, "/") {
		return "", errors.New("caldav/agent: agent path must be absolute")
	}
	u, err := url.Parse(a.endpoint)
	if err != nil {
		return "", fmt.Errorf("caldav/agent: parse endpoint: %w", err)
	}
	u.Path = agentPath
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// drainAndClose discards the remaining body and closes it. CalDAV
// agents do not always return a body on 2xx, but the contract of
// net/http requires the client to drain so the connection can be
// reused.
func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// statusToAgentError maps a non-2xx response status into a DAV error
// the wcaldav handler can render. notFoundLabel parameterises the
// "event" vs "calendar" wording on 404 so the surfaced error matches
// the resource the verb targets. 412 is preserved verbatim; 400 and
// other 4xx codes keep their codes; everything else becomes 502 Bad
// Gateway so callers never see raw upstream bodies.
func statusToAgentError(action, notFoundLabel string, resp *http.Response) error {
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusNotFound:
		return davNotFound(notFoundLabel)
	case http.StatusPreconditionFailed:
		return dav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("caldav/agent: %s: precondition failed", action))
	case http.StatusBadRequest:
		return davBadRequest(action + ": agent rejected request")
	case http.StatusConflict:
		return dav.NewHTTPError(http.StatusConflict, fmt.Errorf("caldav/agent: %s: conflict", action))
	case http.StatusForbidden:
		return dav.NewHTTPError(http.StatusForbidden, fmt.Errorf("caldav/agent: %s: forbidden", action))
	case http.StatusRequestEntityTooLarge:
		return dav.NewHTTPError(http.StatusRequestEntityTooLarge, fmt.Errorf("caldav/agent: %s: payload too large", action))
	}
	return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("caldav/agent: %s: upstream status %d", action, resp.StatusCode))
}

// ----- CreateCalendar (MKCOL) -----

// mkCalendarBody is the minimal RFC 4791 §5.3.1 / wcaldav.mkcolReq
// shape: a single set/prop carrying the calendar resource type plus
// the display name. wcaldav.Handler's Mkcol parser walks
// `<DAV:mkcol><DAV:set><DAV:prop><DAV:resourcetype/><DAV:displayname/>`
// so we mirror the field ordering and explicit namespace prefixes;
// emitting the body with `xml.Marshal` here would produce attribute
// soup the parser doesn't accept.
type mkCalendarBody struct {
	XMLName     xml.Name `xml:"D:mkcol"`
	XMLNSDAV    string   `xml:"xmlns:D,attr"`
	XMLNSCalDAV string   `xml:"xmlns:C,attr"`
	Set         mkCalendarSet
}

type mkCalendarSet struct {
	XMLName xml.Name       `xml:"D:set"`
	Prop    mkCalendarProp `xml:"D:prop"`
}

type mkCalendarProp struct {
	ResourceType mkCalendarResourceType
	DisplayName  string `xml:"D:displayname,omitempty"`
}

type mkCalendarResourceType struct {
	XMLName    xml.Name         `xml:"D:resourcetype"`
	Collection mkCalendarEmpty  `xml:"D:collection"`
	Calendar   mkCalendarCalDAV `xml:"C:calendar"`
}

type mkCalendarEmpty struct{}

type mkCalendarCalDAV struct {
	XMLName xml.Name `xml:"C:calendar"`
}

// CreateCalendar forwards MKCOL against the agent. wcaldav.Client
// does not expose a MKCOL helper, so we build the request manually
// off the AgentBackend's *http.Client (the same transport the
// wcaldav.Client uses for the other verbs) and reuse the basic-auth
// header helper for the Authorization line. Cross-account paths
// surface as 404 so a probe cannot enumerate other tenants by
// guessing UUIDs.
func (a *AgentBackend) CreateCalendar(ctx context.Context, cal *wcaldav.Calendar) error {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	password, ok := CredentialFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	if cal == nil {
		return davBadRequest("missing calendar payload")
	}
	pathAcc, slug, err := a.parsePanelCalendarPath(cal.Path)
	if err != nil {
		return err
	}
	if pathAcc != accountID {
		return davNotFound("calendar")
	}
	displayName := strings.TrimSpace(cal.Name)
	if displayName == "" {
		displayName = slug
	}
	body := mkCalendarBody{
		XMLNSDAV:    "DAV:",
		XMLNSCalDAV: "urn:ietf:params:xml:ns:caldav",
		Set: mkCalendarSet{
			Prop: mkCalendarProp{
				DisplayName: displayName,
			},
		},
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(&body); err != nil {
		return dav.NewHTTPError(http.StatusInternalServerError, fmt.Errorf("caldav/agent: encode mkcol body: %w", err))
	}
	header := http.Header{}
	header.Set("Content-Type", "application/xml; charset=\"utf-8\"")
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, "MKCOL", a.agentCalendarCollectionPath(ownerEmail, slug), &buf, header)
	if err != nil {
		return agentRequestFailed("create calendar", err)
	}
	if resp.StatusCode/100 != 2 {
		return statusToAgentError("create calendar", "calendar", resp)
	}
	drainAndClose(resp)
	return nil
}

// ----- GetCalendarObject -----

// GetCalendarObject forwards GET to the agent and rewrites the returned
// CalendarObject.Path from agent format back to panel format so the
// wcaldav.Handler emits the correct Location/href.
// CalendarCompRequest is ignored (matches Phase 4 behaviour); v1
// always returns the raw VCALENDAR.
func (a *AgentBackend) GetCalendarObject(ctx context.Context, urlPath string, _ *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error) {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	password, ok := CredentialFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("event")
	}
	header := http.Header{}
	header.Set("Accept", ical.MIMEType)
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, http.MethodGet, a.agentResourcePath(ownerEmail, slug, resource), nil, header)
	if err != nil {
		return nil, agentRequestFailed("get calendar object", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusToAgentError("get calendar object", "event", resp)
	}
	defer drainAndClose(resp)
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, ical.MIMEType) {
		return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("caldav/agent: get calendar object: invalid content type"))
	}
	wireCal, err := ical.NewDecoder(resp.Body).Decode()
	if err != nil {
		return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("caldav/agent: get calendar object: invalid iCalendar response"))
	}
	co := &wcaldav.CalendarObject{
		Path: a.panelResourcePath(accountID, slug, resource),
		Data: wireCal,
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		if unq, uerr := strconv.Unquote(etag); uerr == nil {
			co.ETag = unq
		} else {
			co.ETag = etag
		}
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		n, perr := strconv.ParseInt(cl, 10, 64)
		if perr != nil {
			return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("caldav/agent: get calendar object: invalid content length"))
		}
		co.ContentLength = n
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		t, perr := http.ParseTime(lm)
		if perr != nil {
			return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("caldav/agent: get calendar object: invalid last modified"))
		}
		co.ModTime = t
	}
	return co, nil
}

// ----- PutCalendarObject -----

// PutCalendarObject forwards PUT to the agent with If-Match /
// If-None-Match passed straight through as wire headers.
// wcaldav.Client.PutCalendarObject does not expose conditional
// headers, so we build the request via the internal *http.Client.
// The iCalendar body is re-serialised from the parsed *ical.Calendar
// to mirror the Phase 4 backend's contract (parse → serialise →
// validate).
func (a *AgentBackend) PutCalendarObject(ctx context.Context, urlPath string, cal *ical.Calendar, opts *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error) {
	if cal == nil {
		return nil, davBadRequest("missing iCalendar payload")
	}
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	password, ok := CredentialFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("event")
	}
	raw, err := serialiseCalendar(cal)
	if err != nil {
		return nil, davBadRequest("re-serialise iCalendar: " + err.Error())
	}
	if len(raw) > MaxRawICalBytes {
		return nil, dav.NewHTTPError(http.StatusRequestEntityTooLarge, errors.New("caldav: iCalendar body exceeds 1 MiB"))
	}
	header := http.Header{}
	header.Set("Content-Type", ical.MIMEType)
	header.Set("Content-Length", strconv.Itoa(len(raw)))
	if opts != nil {
		if opts.IfMatch.IsSet() {
			header.Set("If-Match", string(opts.IfMatch))
		}
		if opts.IfNoneMatch.IsSet() {
			header.Set("If-None-Match", string(opts.IfNoneMatch))
		}
	}
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, http.MethodPut, a.agentResourcePath(ownerEmail, slug, resource), bytes.NewReader(raw), header)
	if err != nil {
		return nil, agentRequestFailed("put calendar object", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusToAgentError("put calendar object", "event", resp)
	}
	defer drainAndClose(resp)
	co := &wcaldav.CalendarObject{Path: a.panelResourcePath(accountID, slug, resource)}
	if etag := resp.Header.Get("ETag"); etag != "" {
		if unq, uerr := strconv.Unquote(etag); uerr == nil {
			co.ETag = unq
		} else {
			co.ETag = etag
		}
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, perr := http.ParseTime(lm); perr == nil {
			co.ModTime = t
		}
	}
	co.ContentLength = int64(len(raw))
	co.Data = cal
	return co, nil
}

// ----- DeleteCalendarObject -----

// DeleteCalendarObject forwards DELETE with the If-Match header from
// the request context (the wcaldav wrapper stamps it on every inbound
// request via withDAVRequestGuards / contextWithDAVConditionals so
// callers see the same precondition semantics as the retired panel
// backend.
// wcaldav.Client has no DELETE helper, so this method builds the
// request manually off the AgentBackend's *http.Client.
func (a *AgentBackend) DeleteCalendarObject(ctx context.Context, urlPath string) error {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	password, ok := CredentialFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return err
	}
	if pathAcc != accountID {
		return davNotFound("event")
	}
	cond := davConditionalsFromContext(ctx)
	header := http.Header{}
	if cond.IfMatch.IsSet() {
		header.Set("If-Match", string(cond.IfMatch))
	}
	if cond.IfNoneMatch.IsSet() {
		header.Set("If-None-Match", string(cond.IfNoneMatch))
	}
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, http.MethodDelete, a.agentResourcePath(ownerEmail, slug, resource), nil, header)
	if err != nil {
		return agentRequestFailed("delete calendar object", err)
	}
	if resp.StatusCode/100 != 2 {
		return statusToAgentError("delete calendar object", "event", resp)
	}
	drainAndClose(resp)
	return nil
}

// ----- ListCalendarObjects / QueryCalendarObjects -----
//
// Both verbs hit the agent through one REPORT calendar-query so we
// share a single path-translation pass. The outbound query asks for
// the full calendar object set with a root `<comp-filter
// name="VCALENDAR"/>`; QueryCalendarObjects then applies the caller's
// filter locally. That keeps AgentBackend's filtering behavior aligned
// with the local Backend and avoids relying on wcaldav.Client's partial
// comp-filter encoder for forwarded query semantics.

func allCalendarDataRequest() wcaldav.CalendarCompRequest {
	return wcaldav.CalendarCompRequest{Name: "VCALENDAR", AllProps: true, AllComps: true}
}

func rootCompRequest(in wcaldav.CalendarCompRequest) wcaldav.CalendarCompRequest {
	if in.Name == "" && !in.AllProps && len(in.Props) == 0 && !in.AllComps && len(in.Comps) == 0 && in.Expand == nil {
		return allCalendarDataRequest()
	}
	if in.Name == "" {
		in.Name = "VCALENDAR"
	}
	return in
}

// ListCalendarObjects forwards a no-filter REPORT calendar-query to
// the agent and translates every returned CalendarObject.Path from
// agent format (`/dav/calendar/<mailbox>/<slug>/<resource>`) back to
// panel format. Rows whose href falls outside the authenticated
// mailbox, whose slug does not match the requested calendar, or whose
// slug/resource fails the panel-side validators are dropped silently,
// matching the ListCalendars filter logic.
// CalendarCompRequest keeps the caller's property/component request
// when non-nil, but an empty root component name is normalised to
// VCALENDAR so wcaldav.Client emits a valid calendar-data request. A
// nil or zero request falls back to AllProps/AllComps so the agent
// emits the full VCALENDAR body for each row.
func (a *AgentBackend) ListCalendarObjects(ctx context.Context, urlPath string, req *wcaldav.CalendarCompRequest) ([]wcaldav.CalendarObject, error) {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	if _, ok := CredentialFromContext(ctx); !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelCalendarPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("calendar")
	}
	compReq := allCalendarDataRequest()
	if req != nil {
		compReq = rootCompRequest(*req)
	}
	return a.listAgentCalendarObjects(ctx, accountID, ownerEmail, slug, compReq, "list calendar objects")
}

// QueryCalendarObjects forwards a full-data REPORT calendar-query to
// the agent and applies the caller's filter locally. Path
// translation and foreign-mailbox/foreign-calendar dropping follow the
// same rules as ListCalendarObjects so the public URL space stays
// consistent with the retired panel backend.
func (a *AgentBackend) QueryCalendarObjects(ctx context.Context, urlPath string, q *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
	accountID, ownerEmail, ok := AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	if _, ok := CredentialFromContext(ctx); !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelCalendarPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("calendar")
	}
	objs, err := a.listAgentCalendarObjects(ctx, accountID, ownerEmail, slug, allCalendarDataRequest(), "query calendar objects")
	if err != nil {
		return nil, err
	}
	if q == nil || q.CompFilter.Name == "" {
		return objs, nil
	}
	filtered := make([]wcaldav.CalendarObject, 0, len(objs))
	for i := range objs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ok, err := matchCalendarObject(q.CompFilter, &objs[i])
		if err != nil {
			return nil, davBadRequest("calendar-query filter: " + err.Error())
		}
		if ok {
			filtered = append(filtered, objs[i])
		}
	}
	return filtered, nil
}

func (a *AgentBackend) listAgentCalendarObjects(ctx context.Context, accountID uuid.UUID, ownerEmail, slug string, compReq wcaldav.CalendarCompRequest, action string) ([]wcaldav.CalendarObject, error) {
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	query := &wcaldav.CalendarQuery{
		CompRequest: rootCompRequest(compReq),
		CompFilter:  wcaldav.CompFilter{Name: "VCALENDAR"},
	}
	objs, err := client.QueryCalendar(ctx, a.agentCalendarCollectionPath(ownerEmail, slug), query)
	if err != nil {
		return nil, a.mapAgentQueryError(action, "calendar", err)
	}
	return a.translateCalendarObjects(accountID, ownerEmail, slug, objs), nil
}

// translateCalendarObjects rewrites every CalendarObject.Path from
// agent format to panel format, dropping rows whose href falls outside
// the authenticated mailbox or requested calendar so a malformed agent
// response cannot leak hrefs into the panel URL space.
func (a *AgentBackend) translateCalendarObjects(accountID uuid.UUID, mailbox, expectedSlug string, objs []wcaldav.CalendarObject) []wcaldav.CalendarObject {
	out := make([]wcaldav.CalendarObject, 0, len(objs))
	for _, o := range objs {
		slug, resource, perr := a.parseAgentResourcePath(mailbox, o.Path)
		if perr != nil || slug != expectedSlug {
			continue
		}
		translated := o
		translated.Path = a.panelResourcePath(accountID, slug, resource)
		out = append(out, translated)
	}
	return out
}

// mapAgentQueryError preserves the upstream's HTTP status when
// wcaldav.Client surfaced a 4xx so a 404 on the calendar surfaces as
// davNotFound (not 502 Bad Gateway). Transport-level failures and
// non-4xx HTTP errors fall through to the generic redacting mapper.
//
// wcaldav.Client wraps non-2xx upstream responses into an unexported
// *internal.HTTPError; the type is not reachable through go-webdav's
// public API. The error's String() always starts with the HTTP status
// code (e.g. "404 Not Found: ..."), so we parse the leading integer
// to recover the upstream status without taking a dependency on the
// internal package. Transport-level url.Error values start with text
// (e.g. "Get https://..."), so the parse fails cleanly and we fall
// back to the generic redactor.
func (a *AgentBackend) mapAgentQueryError(action, notFoundLabel string, err error) error {
	if err == nil {
		return nil
	}
	if code, ok := extractHTTPStatus(err); ok {
		switch code {
		case http.StatusNotFound:
			return davNotFound(notFoundLabel)
		case http.StatusForbidden:
			return dav.NewHTTPError(http.StatusForbidden, fmt.Errorf("caldav/agent: %s: forbidden", action))
		case http.StatusUnauthorized:
			return dav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("caldav/agent: %s: unauthorized", action))
		case http.StatusBadRequest:
			return davBadRequest(action + ": agent rejected request")
		case http.StatusConflict:
			return dav.NewHTTPError(http.StatusConflict, fmt.Errorf("caldav/agent: %s: conflict", action))
		case http.StatusPreconditionFailed:
			return dav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("caldav/agent: %s: precondition failed", action))
		}
		if code >= 400 && code < 500 {
			return dav.NewHTTPError(code, fmt.Errorf("caldav/agent: %s: upstream status %d", action, code))
		}
		return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("caldav/agent: %s: upstream status %d", action, code))
	}
	return agentRequestFailed(action, err)
}

// extractHTTPStatus reads the leading integer out of an error message
// that follows wcaldav.Client's "<code> <status text>" shape. Returns
// ok=false for anything that does not look like an HTTP status code so
// transport-level failures (url.Error, context cancellation) flow
// through the generic redactor instead.
func extractHTTPStatus(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	msg := err.Error()
	idx := strings.IndexByte(msg, ' ')
	if idx <= 0 {
		return 0, false
	}
	code, perr := strconv.Atoi(msg[:idx])
	if perr != nil {
		return 0, false
	}
	if code < 100 || code > 599 {
		return 0, false
	}
	return code, true
}
