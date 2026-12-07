package carddav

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

	"github.com/emersion/go-vcard"
	dav "github.com/emersion/go-webdav"
	wcarddav "github.com/emersion/go-webdav/carddav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/tlsutil"
)

// AgentBackend implements wcarddav.Backend by forwarding every verb to
// the tenant agent's DAV daemon. It replaced the retired Phase 5
// Postgres-backed Backend while preserving the same wcarddav.Backend
// contract for the handler.
//
// All wcarddav.Backend verbs are live: discovery (principal +
// home-set), addressbook-collection verbs (ListAddressBooks,
// GetAddressBook, CreateAddressBook, DeleteAddressBook), object-level
// CRUD (GetAddressObject, PutAddressObject, DeleteAddressObject),
// and the addressbook-query verbs (ListAddressObjects,
// QueryAddressObjects) all forward to the agent's DAV daemon over
// wcarddav.Client / a.httpClient.
type AgentBackend struct {
	endpoint   string       // agent base URL, e.g. "https://agent.test:8843"
	prefix     string       // panel-side route prefix, e.g. "/dav/contacts"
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
var _ wcarddav.Backend = (*AgentBackend)(nil)

// NewAgentBackend constructs the agent-locality CardDAV backend.
// endpoint is the agent's tenant-facing DAV URL (scheme://host:port,
// no path / query). prefix is the panel-side route the wcarddav
// handler is mounted at (e.g. "/dav/contacts"). Both are required.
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
		prefix = "/dav/contacts"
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
		return "", errors.New("carddav: agent endpoint is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("carddav: agent endpoint must be a valid absolute http(s) URL")
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("carddav: agent endpoint must be an absolute http(s) URL")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("carddav: agent endpoint must use http or https")
	}
	if u.User != nil {
		return "", errors.New("carddav: agent endpoint must not include userinfo")
	}
	if strings.Trim(u.EscapedPath(), "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("carddav: agent endpoint must not include path, query, or fragment")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// CurrentUserPrincipal returns the panel-format principal URL for
// the authenticated account. The wcarddav handler advertises this in
// every PROPFIND so the path scheme has to match what the Phase 5
// backend uses (`/dav/contacts/a_<UUID>/`) -- otherwise the SPA or
// external DAV client would see a different URL space depending on
// locality.
func (a *AgentBackend) CurrentUserPrincipal(ctx context.Context) (string, error) {
	accountID, _, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return "", errAuthMissing
	}
	return a.panelPrincipalPath(accountID), nil
}

// AddressBookHomeSetPath returns the panel-format addressbook-home
// URL. Same rationale as CurrentUserPrincipal: keep the public URL
// space stable after the agent backend replaced the panel backend.
func (a *AgentBackend) AddressBookHomeSetPath(ctx context.Context) (string, error) {
	accountID, _, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return "", errAuthMissing
	}
	return a.panelAddressbookHomePath(accountID), nil
}

func (a *AgentBackend) panelPrincipalPath(accountID uuid.UUID) string {
	return path.Join(a.prefix, "a_"+accountID.String()) + "/"
}

func (a *AgentBackend) panelAddressbookHomePath(accountID uuid.UUID) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "addressbooks") + "/"
}

// agentMailboxRoot returns the agent-side addressbook-home root for
// the given mailbox as a *logical* path: the mailbox segment is the
// raw address (e.g. "alice+work@example.org"), not its percent-encoded
// form. wcarddav.Client.NewRequest hands the path to url.URL.Path and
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
// form. Outbound DAV verbs go through wcarddav.Client, whose
// internal.ResolveHref stuffs the path into url.URL.Path and re-
// escapes during request marshalling: pre-encoding here would
// produce "%2540" on the wire. Multistatus responses come back
// through url.Parse, which decodes the segment, so the comparison
// also uses the logical form.
//
// The DAV-over-panel reverse proxy (internal/http/proxy/dav.go) has
// its own escape helper because it builds the outbound URL string
// directly without going through wcarddav.Client.

// panelAddressbookPath assembles the panel-format URL for an address
// book collection. Mirrors the retired panel backend shape so the
// public URL space is stable after the agent backend replaced it.
func (a *AgentBackend) panelAddressbookPath(accountID uuid.UUID, slug string) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "addressbooks", slug) + "/"
}

func normalizeAgentAddressBook(ab wcarddav.AddressBook) wcarddav.AddressBook {
	if ab.MaxResourceSize <= 0 || ab.MaxResourceSize > MaxRawVCardBytes {
		ab.MaxResourceSize = MaxRawVCardBytes
	}
	return ab
}

// parsePanelAddressbookPath decodes a panel-format addressbook URL
// into the authenticated account id and slug. Bad input surfaces as
// davNotFound("addressbook"), mirroring Backend.parseAddressbookPath
// so a probe cannot tell "exists" from "malformed".
func (a *AgentBackend) parsePanelAddressbookPath(urlPath string) (uuid.UUID, string, error) {
	prefix := a.prefix + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	clean := strings.TrimPrefix(urlPath, prefix)
	clean = strings.TrimSuffix(clean, "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 3 {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	if !strings.HasPrefix(parts[0], "a_") {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	accountID, err := uuid.Parse(strings.TrimPrefix(parts[0], "a_"))
	if err != nil {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	if parts[1] != "addressbooks" {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	slug := parts[2]
	if !ValidSlug(slug) {
		return uuid.Nil, "", davNotFound("addressbook")
	}
	return accountID, slug, nil
}

// parseAgentAddressbookPath plucks the slug back out of an agent-
// format addressbook URL the wcarddav.Client returned in a
// multistatus body. The href in the response has been through
// url.Parse so its Path is already %-decoded -- the comparison uses
// the raw mailbox string, not the percent-encoded segment. Mailbox
// mismatch or anything outside the expected shape is treated as a
// parse error so the caller can drop the row rather than propagating
// an attacker-controlled path back into the panel URL space.
func (a *AgentBackend) parseAgentAddressbookPath(mailbox, urlPath string) (string, error) {
	prefix := a.prefix + "/" + mailbox + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return "", fmt.Errorf("carddav/agent: response path %q outside mailbox scope", urlPath)
	}
	rest := strings.TrimPrefix(urlPath, prefix)
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" || strings.Contains(rest, "/") {
		return "", fmt.Errorf("carddav/agent: response path %q is not a single-segment slug", urlPath)
	}
	if !ValidSlug(rest) {
		return "", fmt.Errorf("carddav/agent: response slug %q is not a valid slug", rest)
	}
	return rest, nil
}

// parseAgentResourcePath plucks the (slug, resource) pair back out of
// an agent-format resource URL the wcarddav.Client returned in a
// multistatus body (one entry per row in a REPORT addressbook-query).
// Mirrors parseAgentAddressbookPath: mailbox mismatch, malformed
// slug, or anything outside the expected two-segment shape is
// treated as a parse error so the caller can drop the row rather
// than propagating an attacker-controlled path into the panel URL
// space.
func (a *AgentBackend) parseAgentResourcePath(mailbox, urlPath string) (string, string, error) {
	prefix := a.prefix + "/" + mailbox + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return "", "", fmt.Errorf("carddav/agent: response path %q outside mailbox scope", urlPath)
	}
	rest := strings.TrimPrefix(urlPath, prefix)
	// Resource hrefs are not collection URLs and must not end in '/'.
	if rest == "" || strings.HasSuffix(rest, "/") {
		return "", "", fmt.Errorf("carddav/agent: response path %q is not a resource", urlPath)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("carddav/agent: response path %q is not <slug>/<resource>", urlPath)
	}
	slug, resource := parts[0], parts[1]
	if !ValidSlug(slug) {
		return "", "", fmt.Errorf("carddav/agent: response slug %q is not a valid slug", slug)
	}
	if !ValidResourceName(resource) {
		return "", "", fmt.Errorf("carddav/agent: response resource %q is not a valid resource name", resource)
	}
	return slug, resource, nil
}

// panelResourcePath assembles the panel-format URL for one contact
// resource. Mirrors the retired panel backend shape so the public URL
// space is stable after the agent backend replaced it.
func (a *AgentBackend) panelResourcePath(accountID uuid.UUID, slug, resource string) string {
	return path.Join(a.prefix, "a_"+accountID.String(), "addressbooks", slug, resource)
}

// parsePanelResourcePath decodes a panel-format resource URL into
// the authenticated account id, addressbook slug, and resource name.
// Bad input surfaces as davNotFound("contact") so a probe cannot
// distinguish "exists" from "malformed".
func (a *AgentBackend) parsePanelResourcePath(urlPath string) (uuid.UUID, string, string, error) {
	prefix := a.prefix + "/"
	if !strings.HasPrefix(urlPath, prefix) {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	clean := strings.TrimPrefix(urlPath, prefix)
	clean = strings.TrimSuffix(clean, "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 4 {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	if !strings.HasPrefix(parts[0], "a_") {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	accountID, err := uuid.Parse(strings.TrimPrefix(parts[0], "a_"))
	if err != nil {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	if parts[1] != "addressbooks" {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	slug := parts[2]
	if !ValidSlug(slug) {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	name := parts[3]
	if !ValidResourceName(name) {
		return uuid.Nil, "", "", davNotFound("contact")
	}
	return accountID, slug, name, nil
}

// agentAddressbookCollectionPath builds the agent-side addressbook
// collection URL (`/dav/contacts/<mailbox>/<slug>/`) for a given
// mailbox + slug pair. Same logical-path reasoning as
// agentMailboxRoot: the mailbox segment is the raw address and gets
// re-escaped at request marshalling time.
func (a *AgentBackend) agentAddressbookCollectionPath(mailbox, slug string) string {
	return a.prefix + "/" + mailbox + "/" + slug + "/"
}

// agentResourcePath builds the agent-side resource URL
// (`/dav/contacts/<mailbox>/<slug>/<resource>.vcf`).
func (a *AgentBackend) agentResourcePath(mailbox, slug, resource string) string {
	return a.prefix + "/" + mailbox + "/" + slug + "/" + resource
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

// newAgentClient builds a per-request wcarddav.Client that points at
// the agent endpoint and carries the verified mailbox credential. The
// password slice is owned by the AuthMiddleware: callers must finish
// every DAV verb before ServeHTTP unwinds so the slice is still live.
func (a *AgentBackend) newAgentClient(ctx context.Context) (*wcarddav.Client, string, error) {
	_, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, "", errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return nil, "", errAuthMissing
	}
	authClient := &basicAuthHTTPClient{
		base:     a.httpClient,
		mailbox:  ownerEmail,
		password: password,
	}
	client, err := wcarddav.NewClient(authClient, a.endpoint)
	if err != nil {
		return nil, "", fmt.Errorf("carddav/agent: build client: %w", err)
	}
	return client, ownerEmail, nil
}

func agentRequestFailed(action string, err error) error {
	return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("carddav/agent: %s: %w", action, redactAgentError(err)))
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

// ----- ListAddressBooks + GetAddressBook -----

// ListAddressBooks forwards the addressbook-home PROPFIND to the
// agent's DAV daemon and translates each returned address book path
// from agent format (`/dav/contacts/<mailbox>/<slug>/`) back to panel
// format (`/dav/contacts/a_<UUID>/addressbooks/<slug>/`). Address
// books whose path does not match the authenticated mailbox or whose
// slug fails the panel-side validator are dropped silently so a
// malformed agent response cannot leak hrefs into the panel URL
// space.
func (a *AgentBackend) ListAddressBooks(ctx context.Context) ([]wcarddav.AddressBook, error) {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	home := a.agentMailboxRoot(ownerEmail)
	books, err := client.FindAddressBooks(ctx, home)
	if err != nil {
		return nil, agentRequestFailed("list addressbooks", err)
	}
	out := make([]wcarddav.AddressBook, 0, len(books))
	for _, ab := range books {
		slug, perr := a.parseAgentAddressbookPath(ownerEmail, ab.Path)
		if perr != nil {
			continue
		}
		translated := normalizeAgentAddressBook(ab)
		translated.Path = a.panelAddressbookPath(accountID, slug)
		out = append(out, translated)
	}
	return out, nil
}

// GetAddressBook forwards an addressbook-collection PROPFIND to the
// agent. The wcarddav.Client API does not expose a depth-0 PROPFIND
// on a specific addressbook, so we route through FindAddressBooks on
// the mailbox home and pick the entry whose slug matches the panel
// path. Cross-account paths surface as 404 so a probe cannot
// enumerate other tenants by guessing UUIDs.
func (a *AgentBackend) GetAddressBook(ctx context.Context, urlPath string) (*wcarddav.AddressBook, error) {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelAddressbookPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("addressbook")
	}
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	home := a.agentMailboxRoot(ownerEmail)
	books, err := client.FindAddressBooks(ctx, home)
	if err != nil {
		return nil, agentRequestFailed("get addressbook", err)
	}
	for _, ab := range books {
		gotSlug, perr := a.parseAgentAddressbookPath(ownerEmail, ab.Path)
		if perr != nil || gotSlug != slug {
			continue
		}
		translated := normalizeAgentAddressBook(ab)
		translated.Path = a.panelAddressbookPath(accountID, slug)
		return &translated, nil
	}
	return nil, davNotFound("addressbook")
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
		return "", errors.New("carddav/agent: agent path must be absolute")
	}
	u, err := url.Parse(a.endpoint)
	if err != nil {
		return "", fmt.Errorf("carddav/agent: parse endpoint: %w", err)
	}
	u.Path = agentPath
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// drainAndClose discards the remaining body and closes it. CardDAV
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
// the wcarddav handler can render. notFoundLabel parameterises the
// "contact" vs "addressbook" wording on 404 so the surfaced error
// matches the resource the verb targets. 412 is preserved verbatim;
// 400 and other 4xx codes keep their codes; everything else becomes
// 502 Bad Gateway so callers never see raw upstream bodies.
func statusToAgentError(action, notFoundLabel string, resp *http.Response) error {
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusNotFound:
		return davNotFound(notFoundLabel)
	case http.StatusPreconditionFailed:
		return dav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("carddav/agent: %s: precondition failed", action))
	case http.StatusBadRequest:
		return davBadRequest(action + ": agent rejected request")
	case http.StatusConflict:
		return dav.NewHTTPError(http.StatusConflict, fmt.Errorf("carddav/agent: %s: conflict", action))
	case http.StatusForbidden:
		return dav.NewHTTPError(http.StatusForbidden, fmt.Errorf("carddav/agent: %s: forbidden", action))
	case http.StatusRequestEntityTooLarge:
		return dav.NewHTTPError(http.StatusRequestEntityTooLarge, fmt.Errorf("carddav/agent: %s: payload too large", action))
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return dav.NewHTTPError(resp.StatusCode, fmt.Errorf("carddav/agent: %s: upstream status %d", action, resp.StatusCode))
	}
	return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("carddav/agent: %s: upstream status %d", action, resp.StatusCode))
}

// ----- CreateAddressBook / DeleteAddressBook (MKCOL / DELETE) -----

// mkAddressbookBody is the minimal RFC 6352 §6.3.2 / wcarddav.mkcolReq
// shape: a single set/prop carrying the addressbook resource type plus
// the display name (and optional description). wcarddav.Handler's
// Mkcol parser walks
// `<DAV:mkcol><DAV:set><DAV:prop><DAV:resourcetype/><DAV:displayname/>`
// so we mirror the field ordering and explicit namespace prefixes;
// emitting the body with `xml.Marshal` here would produce attribute
// soup the parser doesn't accept.
type mkAddressbookBody struct {
	XMLName      xml.Name `xml:"D:mkcol"`
	XMLNSDAV     string   `xml:"xmlns:D,attr"`
	XMLNSCardDAV string   `xml:"xmlns:C,attr"`
	Set          mkAddressbookSet
}

type mkAddressbookSet struct {
	XMLName xml.Name          `xml:"D:set"`
	Prop    mkAddressbookProp `xml:"D:prop"`
}

type mkAddressbookProp struct {
	ResourceType mkAddressbookResourceType
	DisplayName  string `xml:"D:displayname,omitempty"`
	Description  string `xml:"C:addressbook-description,omitempty"`
}

type mkAddressbookResourceType struct {
	XMLName     xml.Name             `xml:"D:resourcetype"`
	Collection  mkAddressbookEmpty   `xml:"D:collection"`
	AddressBook mkAddressbookCardDAV `xml:"C:addressbook"`
}

type mkAddressbookEmpty struct{}

type mkAddressbookCardDAV struct {
	XMLName xml.Name `xml:"C:addressbook"`
}

// CreateAddressBook forwards MKCOL against the agent. wcarddav.Client
// does not expose a MKCOL helper, so we build the request manually
// off the AgentBackend's *http.Client (the same transport the
// wcarddav.Client uses for the other verbs) and reuse the basic-auth
// header helper for the Authorization line. Cross-account paths
// surface as 404 so a probe cannot enumerate other tenants by
// guessing UUIDs.
func (a *AgentBackend) CreateAddressBook(ctx context.Context, ab *wcarddav.AddressBook) error {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	if ab == nil {
		return davBadRequest("missing addressbook payload")
	}
	pathAcc, slug, err := a.parsePanelAddressbookPath(ab.Path)
	if err != nil {
		return err
	}
	if pathAcc != accountID {
		return davNotFound("addressbook")
	}
	displayName := strings.TrimSpace(ab.Name)
	if displayName == "" {
		displayName = slug
	}
	body := mkAddressbookBody{
		XMLNSDAV:     "DAV:",
		XMLNSCardDAV: "urn:ietf:params:xml:ns:carddav",
		Set: mkAddressbookSet{
			Prop: mkAddressbookProp{
				DisplayName: displayName,
				Description: strings.TrimSpace(ab.Description),
			},
		},
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(&body); err != nil {
		return dav.NewHTTPError(http.StatusInternalServerError, fmt.Errorf("carddav/agent: encode mkcol body: %w", err))
	}
	header := http.Header{}
	header.Set("Content-Type", "application/xml; charset=\"utf-8\"")
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, "MKCOL", a.agentAddressbookCollectionPath(ownerEmail, slug), &buf, header)
	if err != nil {
		return agentRequestFailed("create addressbook", err)
	}
	if resp.StatusCode/100 != 2 {
		return statusToAgentError("create addressbook", "addressbook", resp)
	}
	drainAndClose(resp)
	return nil
}

// DeleteAddressBook forwards DELETE against the agent's addressbook
// collection URL. wcarddav.Client has no DELETE helper, so we build
// the request manually off the AgentBackend's *http.Client. Cross-
// account paths surface as 404.
func (a *AgentBackend) DeleteAddressBook(ctx context.Context, urlPath string) error {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelAddressbookPath(urlPath)
	if err != nil {
		return err
	}
	if pathAcc != accountID {
		return davNotFound("addressbook")
	}
	cond := davConditionalsFromContext(ctx)
	header := http.Header{}
	if cond.IfMatch.IsSet() {
		header.Set("If-Match", string(cond.IfMatch))
	}
	if cond.IfNoneMatch.IsSet() {
		header.Set("If-None-Match", string(cond.IfNoneMatch))
	}
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, http.MethodDelete, a.agentAddressbookCollectionPath(ownerEmail, slug), nil, header)
	if err != nil {
		return agentRequestFailed("delete addressbook", err)
	}
	if resp.StatusCode/100 != 2 {
		return statusToAgentError("delete addressbook", "addressbook", resp)
	}
	drainAndClose(resp)
	return nil
}

// ----- GetAddressObject -----

// GetAddressObject forwards GET to the agent and rewrites the
// returned AddressObject.Path from agent format back to panel format
// so the wcarddav.Handler emits the correct Location/href. The raw
// GET always fetches the full vCard; AddressDataRequest projection is
// applied locally so addressbook-multiget matches the local Backend.
func (a *AgentBackend) GetAddressObject(ctx context.Context, urlPath string, req *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error) {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("contact")
	}
	header := http.Header{}
	header.Set("Accept", vcard.MIMEType)
	resp, err := a.doAgentRequest(ctx, ownerEmail, password, http.MethodGet, a.agentResourcePath(ownerEmail, slug, resource), nil, header)
	if err != nil {
		return nil, agentRequestFailed("get address object", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusToAgentError("get address object", "contact", resp)
	}
	defer drainAndClose(resp)
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, vcard.MIMEType) {
		return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("carddav/agent: get address object: invalid content type"))
	}
	card, err := vcard.NewDecoder(resp.Body).Decode()
	if err != nil {
		return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("carddav/agent: get address object: invalid vCard response"))
	}
	ao := &wcarddav.AddressObject{
		Path: a.panelResourcePath(accountID, slug, resource),
		Card: card,
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		if unq, uerr := strconv.Unquote(etag); uerr == nil {
			ao.ETag = unq
		} else {
			ao.ETag = etag
		}
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		n, perr := strconv.ParseInt(cl, 10, 64)
		if perr != nil {
			return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("carddav/agent: get address object: invalid content length"))
		}
		ao.ContentLength = n
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		t, perr := http.ParseTime(lm)
		if perr != nil {
			return nil, dav.NewHTTPError(http.StatusBadGateway, errors.New("carddav/agent: get address object: invalid last modified"))
		}
		ao.ModTime = t
	}
	return filterAddressObject(req, ao), nil
}

// ----- PutAddressObject -----

// PutAddressObject forwards PUT to the agent with If-Match /
// If-None-Match passed straight through as wire headers.
// wcarddav.Client.PutAddressObject does not expose conditional
// headers, so we build the request via the internal *http.Client.
// The vCard body is re-serialised from the parsed vcard.Card to
// mirror the Phase 5 backend's contract (parse -> serialise ->
// validate).
func (a *AgentBackend) PutAddressObject(ctx context.Context, urlPath string, card vcard.Card, opts *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error) {
	if card == nil {
		return nil, davBadRequest("missing vCard payload")
	}
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("contact")
	}
	raw, err := encodeVCard(card)
	if err != nil {
		return nil, davBadRequest("re-serialise vcard: " + err.Error())
	}
	if len(raw) > MaxRawVCardBytes {
		return nil, dav.NewHTTPError(http.StatusRequestEntityTooLarge, errors.New("carddav: vcard body exceeds 256 KiB"))
	}
	header := http.Header{}
	header.Set("Content-Type", vcard.MIMEType)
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
		return nil, agentRequestFailed("put address object", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusToAgentError("put address object", "contact", resp)
	}
	defer drainAndClose(resp)
	ao := &wcarddav.AddressObject{Path: a.panelResourcePath(accountID, slug, resource)}
	if etag := resp.Header.Get("ETag"); etag != "" {
		if unq, uerr := strconv.Unquote(etag); uerr == nil {
			ao.ETag = unq
		} else {
			ao.ETag = etag
		}
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, perr := http.ParseTime(lm); perr == nil {
			ao.ModTime = t
		}
	}
	ao.ContentLength = int64(len(raw))
	ao.Card = card
	return ao, nil
}

// ----- DeleteAddressObject -----

// DeleteAddressObject forwards DELETE with the If-Match header from
// the request context. The carddav wrapper (B3d wiring) stamps it on
// every inbound request via contextWithDAVConditionals so callers see
// the same precondition semantics as the retired panel backend.
// wcarddav.Client has no DELETE helper, so this method builds the
// request manually off the AgentBackend's *http.Client.
func (a *AgentBackend) DeleteAddressObject(ctx context.Context, urlPath string) error {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	password, ok := caldav.CredentialFromContext(ctx)
	if !ok {
		return errAuthMissing
	}
	pathAcc, slug, resource, err := a.parsePanelResourcePath(urlPath)
	if err != nil {
		return err
	}
	if pathAcc != accountID {
		return davNotFound("contact")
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
		return agentRequestFailed("delete address object", err)
	}
	if resp.StatusCode/100 != 2 {
		return statusToAgentError("delete address object", "contact", resp)
	}
	drainAndClose(resp)
	return nil
}

// ----- ListAddressObjects / QueryAddressObjects -----
//
// Both verbs hit the agent through one REPORT addressbook-query so
// we share a single path-translation pass. The outbound query asks
// for the full vCard set with a single FN prop-filter
// (is-not-defined=false) so the body is well-formed (an empty
// addressbook-query without prop-filter would be rejected by the
// strict wcarddav server-side parser). QueryAddressObjects then
// applies the caller's filter locally. That keeps AgentBackend's
// filtering behavior aligned with the local Backend and avoids
// relying on wcarddav.Client's partial filter encoder for forwarded
// query semantics.

// allAddressDataRequest asks the agent for the full vCard body for
// every row so local filtering has the entire card to evaluate.
func allAddressDataRequest() wcarddav.AddressDataRequest {
	return wcarddav.AddressDataRequest{AllProp: true}
}

// ListAddressObjects forwards a no-filter REPORT addressbook-query
// to the agent and translates every returned AddressObject.Path from
// agent format (`/dav/contacts/<mailbox>/<slug>/<resource>.vcf`)
// back to panel format. Rows whose href falls outside the
// authenticated mailbox, whose slug does not match the requested
// addressbook, or whose slug/resource fails the panel-side
// validators are dropped silently, matching the ListAddressBooks
// filter logic. AddressDataRequest is forwarded to the agent. A nil
// request falls back to AllProp so the agent emits every property for
// each row.
func (a *AgentBackend) ListAddressObjects(ctx context.Context, urlPath string, req *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error) {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	if _, ok := caldav.CredentialFromContext(ctx); !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelAddressbookPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("addressbook")
	}
	dataReq := allAddressDataRequest()
	if req != nil {
		dataReq = *req
	}
	return a.listAgentAddressObjects(ctx, accountID, ownerEmail, slug, dataReq, "list address objects")
}

// QueryAddressObjects forwards a full-data REPORT addressbook-query
// to the agent and applies the caller's filter locally. Path
// translation and foreign-mailbox/foreign-addressbook dropping follow
// the same rules as ListAddressObjects so the public URL space stays
// consistent with the retired panel backend.
func (a *AgentBackend) QueryAddressObjects(ctx context.Context, urlPath string, q *wcarddav.AddressBookQuery) ([]wcarddav.AddressObject, error) {
	accountID, ownerEmail, ok := caldav.AccountFromContext(ctx)
	if !ok {
		return nil, errAuthMissing
	}
	if _, ok := caldav.CredentialFromContext(ctx); !ok {
		return nil, errAuthMissing
	}
	pathAcc, slug, err := a.parsePanelAddressbookPath(urlPath)
	if err != nil {
		return nil, err
	}
	if pathAcc != accountID {
		return nil, davNotFound("addressbook")
	}
	objs, err := a.listAgentAddressObjects(ctx, accountID, ownerEmail, slug, allAddressDataRequest(), "query address objects")
	if err != nil {
		return nil, err
	}
	if q == nil {
		return objs, nil
	}
	matched := make([]wcarddav.AddressObject, 0, len(objs))
	for _, obj := range objs {
		ok, err := cardMatchesPropFilters(obj.Card, q.PropFilters, q.FilterTest)
		if err != nil {
			return nil, davBadRequest("addressbook-query filter: " + err.Error())
		}
		if ok {
			matched = append(matched, obj)
		}
	}
	if q.Limit > 0 && len(matched) > q.Limit {
		matched = matched[:q.Limit]
	}
	return filterAddressObjects(&q.DataRequest, matched), nil
}

func (a *AgentBackend) listAgentAddressObjects(ctx context.Context, accountID uuid.UUID, ownerEmail, slug string, dataReq wcarddav.AddressDataRequest, action string) ([]wcarddav.AddressObject, error) {
	client, _, err := a.newAgentClient(ctx)
	if err != nil {
		return nil, err
	}
	// The wcarddav addressbook-query body requires at least one
	// prop-filter to be well-formed -- emersion's server-side parser
	// rejects an empty filter element. We send a single
	// FN/is-not-defined=false filter that matches every vCard with a
	// formatted-name property (RFC 6350 §6.2.1 marks FN MUST so this
	// is effectively a no-op upstream); local filtering on the
	// returned set is what actually narrows the result list.
	query := &wcarddav.AddressBookQuery{
		DataRequest: dataReq,
		PropFilters: []wcarddav.PropFilter{
			{Name: vcard.FieldFormattedName},
		},
	}
	objs, err := client.QueryAddressBook(ctx, a.agentAddressbookCollectionPath(ownerEmail, slug), query)
	if err != nil {
		return nil, a.mapAgentQueryError(action, "addressbook", err)
	}
	return a.translateAddressObjects(accountID, ownerEmail, slug, objs), nil
}

// translateAddressObjects rewrites every AddressObject.Path from
// agent format to panel format, dropping rows whose href falls
// outside the authenticated mailbox or requested addressbook so a
// malformed agent response cannot leak hrefs into the panel URL
// space.
func (a *AgentBackend) translateAddressObjects(accountID uuid.UUID, mailbox, expectedSlug string, objs []wcarddav.AddressObject) []wcarddav.AddressObject {
	out := make([]wcarddav.AddressObject, 0, len(objs))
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
// wcarddav.Client surfaced a 4xx so a 404 on the addressbook
// surfaces as davNotFound (not 502 Bad Gateway). Transport-level
// failures and non-4xx HTTP errors fall through to the generic
// redacting mapper.
//
// wcarddav.Client wraps non-2xx upstream responses into an
// unexported *internal.HTTPError; the type is not reachable through
// go-webdav's public API. The error's String() always starts with
// the HTTP status code (e.g. "404 Not Found: ..."), so we parse the
// leading integer to recover the upstream status without taking a
// dependency on the internal package. Transport-level url.Error
// values start with text (e.g. "Get https://..."), so the parse
// fails cleanly and we fall back to the generic redactor.
func (a *AgentBackend) mapAgentQueryError(action, notFoundLabel string, err error) error {
	if err == nil {
		return nil
	}
	if code, ok := extractHTTPStatus(err); ok {
		switch code {
		case http.StatusNotFound:
			return davNotFound(notFoundLabel)
		case http.StatusForbidden:
			return dav.NewHTTPError(http.StatusForbidden, fmt.Errorf("carddav/agent: %s: forbidden", action))
		case http.StatusUnauthorized:
			return dav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("carddav/agent: %s: unauthorized", action))
		case http.StatusBadRequest:
			return davBadRequest(action + ": agent rejected request")
		case http.StatusConflict:
			return dav.NewHTTPError(http.StatusConflict, fmt.Errorf("carddav/agent: %s: conflict", action))
		case http.StatusPreconditionFailed:
			return dav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("carddav/agent: %s: precondition failed", action))
		}
		if code >= 400 && code < 500 {
			return dav.NewHTTPError(code, fmt.Errorf("carddav/agent: %s: upstream status %d", action, code))
		}
		return dav.NewHTTPError(http.StatusBadGateway, fmt.Errorf("carddav/agent: %s: upstream status %d", action, code))
	}
	return agentRequestFailed(action, err)
}

// extractHTTPStatus reads the leading integer out of an error
// message that follows wcarddav.Client's "<code> <status text>"
// shape. Returns ok=false for anything that does not look like an
// HTTP status code so transport-level failures (url.Error, context
// cancellation) flow through the generic redactor instead.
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
