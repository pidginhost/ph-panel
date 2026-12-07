package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mailadapter "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/adapter"
	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

const (
	attachmentTestPassword = "correct horse battery staple"
	// attachmentTestHTML is what a hostile sender would attach: markup
	// that runs script if the webmail origin ever renders it.
	attachmentTestHTML = "<!DOCTYPE html><html><script>fetch('/api/rpc',{method:'POST'})</script></html>\n"
)

// attachmentTestMessage carries a text body (leaf 1) and an HTML
// attachment (leaf 2), base64-encoded as real mail would be.
var attachmentTestMessage = "From: mallory@example.test\r\n" +
	"To: alice@example.test\r\n" +
	"Subject: your invoice\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
	"--B\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
	"See attached.\r\n" +
	"--B\r\n" +
	"Content-Type: text/html; name=\"invoice.html\"\r\n" +
	"Content-Disposition: attachment; filename=\"invoice.html\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\n" +
	base64Lines(attachmentTestHTML) +
	"--B--\r\n"

// TestAttachmentDownloadEndToEnd drives the production composition: the
// real router and session middleware, the Email/get adapters, and the
// download handler from newAttachmentHandler, over real IMAP sessions for
// two accounts. It proves the download_url Email/get returns is served to
// the owner as an inert download, and that another account presenting
// the very same URL (same folder slug, UIDVALIDITY and UID in its own
// mailbox) gets 404 and none of the owner's bytes.
func TestAttachmentDownloadEndToEnd(t *testing.T) {
	env := newAttachmentE2E(t)
	alice := env.addAccount(t, "alice@example.test")
	bob := env.addAccount(t, "bob@example.test")
	aliceUID := alice.appendMessage(t, attachmentTestMessage)
	// Bob's INBOX gets the same UIDVALIDITY and UID as Alice's, but his
	// message has no attachment: every id segment of Alice's URL also
	// names something real in Bob's mailbox.
	bobUID := bob.appendMessage(t, "From: a@example.test\r\nTo: bob@example.test\r\nSubject: plain\r\n\r\nno attachment\r\n")
	if aliceUID != bobUID || alice.uidValidity(t) != bob.uidValidity(t) {
		t.Fatalf("fixture must collide: alice uid=%d uv=%d, bob uid=%d uv=%d", aliceUID, alice.uidValidity(t), bobUID, bob.uidValidity(t))
	}
	srv := env.start(t)

	inbox := methods.MailboxSlug("INBOX")
	emailID := "m:" + inbox + ":" + strconv.FormatUint(uint64(alice.uidValidity(t)), 10) + ":" + strconv.FormatUint(uint64(aliceUID), 10)
	att := alice.getSingleAttachment(t, srv, emailID)
	wantURL := "/api/attachment/" + inbox + "/" + strconv.FormatUint(uint64(alice.uidValidity(t)), 10) + "/" + strconv.FormatUint(uint64(aliceUID), 10) + "/2"
	if att.PartID != "2" || att.Name != "invoice.html" || att.Type != "text/html" || att.Size != int64(len(attachmentTestHTML)) || att.DownloadURL != wantURL {
		t.Fatalf("Email/get attachment = %+v, want part 2 invoice.html text/html %d bytes at %s", att, len(attachmentTestHTML), wantURL)
	}

	// Owner: served, byte for byte, as a download no browser renders. No
	// CSRF header is sent: a plain link cannot carry one.
	resp := alice.get(t, srv, att.DownloadURL)
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner download status = %d body = %s", resp.StatusCode, body)
	}
	if string(body) != attachmentTestHTML {
		t.Fatalf("owner download body = %q, want the decoded attachment", body)
	}
	for header, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     `attachment; filename="invoice.html"; filename*=UTF-8''invoice.html`,
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"Cache-Control":           "private, no-store",
	} {
		if got := resp.Header.Values(header); len(got) != 1 || got[0] != want {
			t.Errorf("owner download %s = %q, want %q", header, got, want)
		}
	}

	// Another account: Bob loads his own mailboxes (so his session knows
	// the INBOX slug) and then presents Alice's URL.
	bob.rpc(t, srv, `[["Mailbox/get",{},"0"]]`)
	resp = bob.get(t, srv, att.DownloadURL)
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-account download status = %d body = %s, want 404", resp.StatusCode, body)
	}
	if bytes.Contains(body, []byte("fetch('/api/rpc'")) {
		t.Fatalf("cross-account response leaked the owner's attachment: %s", body)
	}
	if resp.Header.Get("Content-Disposition") != "" {
		t.Fatalf("cross-account 404 carried Content-Disposition %q", resp.Header.Get("Content-Disposition"))
	}

	// No session: refused before any mailbox is touched.
	anon, err := srv.Client().Get(srv.URL + att.DownloadURL)
	if err != nil {
		t.Fatalf("anonymous GET: %v", err)
	}
	anonBody := readAll(t, anon)
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous download status = %d body = %s, want 401", anon.StatusCode, anonBody)
	}
}

func TestAttachmentDownloadColdSessionWithCollidingAccountIDs(t *testing.T) {
	env := newAttachmentE2E(t)
	alice := env.addAccount(t, "alice@example.test")
	bob := env.addAccount(t, "bob@example.test")
	aliceUID := alice.appendMessage(t, attachmentTestMessage)
	const bobBody = "Bob's own attachment\n"
	bobMessage := strings.Replace(attachmentTestMessage, base64Lines(attachmentTestHTML), base64Lines(bobBody), 1)
	bobUID := bob.appendMessage(t, bobMessage)
	require.Equal(t, aliceUID, bobUID)
	require.Equal(t, alice.uidValidity(t), bob.uidValidity(t))
	srv := env.start(t)
	emailID := "m:" + methods.MailboxSlug("INBOX") + ":" + strconv.FormatUint(uint64(alice.uidValidity(t)), 10) + ":" + strconv.FormatUint(uint64(aliceUID), 10)
	att := alice.getSingleAttachment(t, srv, emailID)

	// Bob has not loaded Mailbox/get, as after a session is restored on
	// a fresh process. IDs are mailbox-local, so Alice's tuple resolves
	// to Bob's own attachment without ever returning Alice's bytes.
	resp := bob.get(t, srv, att.DownloadURL)
	body := readAll(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, bobBody, string(body))
}

func TestAttachmentDownloadDeletedMailbox(t *testing.T) {
	env := newAttachmentE2E(t)
	alice := env.addAccount(t, "alice@example.test")
	uid := alice.appendMessage(t, attachmentTestMessage)
	srv := env.start(t)
	emailID := "m:" + methods.MailboxSlug("INBOX") + ":" + strconv.FormatUint(uint64(alice.uidValidity(t)), 10) + ":" + strconv.FormatUint(uint64(uid), 10)
	att := alice.getSingleAttachment(t, srv, emailID)
	require.NoError(t, alice.user.Delete("INBOX"))
	resp := alice.get(t, srv, att.DownloadURL)
	body := readAll(t, resp)
	require.Equal(t, http.StatusNotFound, resp.StatusCode, "%s", body)
	require.Empty(t, resp.Header.Get("Content-Disposition"))
}

func TestAttachmentDownloadAbortsForMalformedTail(t *testing.T) {
	env := newAttachmentE2E(t)
	alice := env.addAccount(t, "alice@example.test")
	payload := strings.Repeat("x", 8192)
	raw := strings.Replace(attachmentTestMessage, base64Lines(attachmentTestHTML), base64Lines(payload), 1)
	raw = strings.Replace(raw, "--B--\r\n", "--B\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\n!!!!\r\n--B--\r\n", 1)
	uid := alice.appendMessage(t, raw)
	srv := env.start(t)
	path := wmhttp.AttachmentDownloadPath(methods.MailboxSlug("INBOX"), alice.uidValidity(t), uid, "2")
	resp := alice.get(t, srv, path)
	defer resp.Body.Close() //nolint:errcheck // deliberately aborted transfer
	body, err := io.ReadAll(resp.Body)
	require.Error(t, err, "the browser must not save a successful download for unparseable mail")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotEmpty(t, body)
	require.True(t, strings.HasPrefix(payload, string(body)))
}

type attachmentE2E struct {
	mem      *imapmemserver.Server
	imapAddr string
	caFile   string
	pool     *wmhttp.MailclientPool
	store    *routerSessionStore
}

type attachmentE2EAccount struct {
	user    *imapmemserver.User
	session domainsession.Session
}

func newAttachmentE2E(t *testing.T) *attachmentE2E {
	t.Helper()
	cert, caFile := attachmentTestIMAPCert(t)
	mem := imapmemserver.New()
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		Caps:      imap.CapSet{imap.CapIMAP4rev1: {}},
	})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("imap server close: %v", err)
		}
		if err := <-serveErr; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("imap server serve: %v", err)
		}
	})
	pool := wmhttp.NewMailclientPool()
	t.Cleanup(pool.CloseAll)
	return &attachmentE2E{
		mem:      mem,
		imapAddr: ln.Addr().String(),
		caFile:   caFile,
		pool:     pool,
		store:    newRouterSessionStore(),
	}
}

// addAccount creates the IMAP user, dials its session connection the way
// Session/login does, and stores the session row.
func (e *attachmentE2E) addAccount(t *testing.T, email string) *attachmentE2EAccount {
	t.Helper()
	user := imapmemserver.NewUser(email, attachmentTestPassword)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("create INBOX for %s: %v", email, err)
	}
	e.mem.AddUser(user)
	host, port, err := net.SplitHostPort(e.imapAddr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mc, err := mailclient.Dial(ctx, mailclient.Config{
		IMAPHost:   host,
		IMAPPort:   port,
		SMTPHost:   host,
		SMTPPort:   "1",
		Username:   email,
		Password:   attachmentTestPassword,
		RootCAFile: e.caFile,
	})
	if err != nil {
		t.Fatalf("dial IMAP for %s: %v", email, err)
	}
	sess := domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     email,
		CSRFToken:      "csrf-" + email,
		ExpiresAt:      time.Now().Add(time.Hour),
	}
	e.store.rows[sess.ID] = sess
	e.pool.Put(sess.ID, mc)
	return &attachmentE2EAccount{user: user, session: sess}
}

func (e *attachmentE2E) start(t *testing.T) *httptest.Server {
	t.Helper()
	svc := domainsession.NewService(e.store, routerTestKeyring(), time.Hour)
	provider := wmhttp.NewContextMailclientProvider(e.pool)
	dispatcher := wmhttp.NewDispatcher()
	dispatcher.Register("Mailbox/get", methods.MailboxGet(mailadapter.NewMailboxLister(provider), mailadapter.NewMailboxState(provider)))
	dispatcher.Register("Email/get", methods.EmailGet(mailadapter.NewFetcher(provider)))
	router := wmhttp.NewRouter(wmhttp.RouterDeps{
		Dispatcher:    dispatcher,
		OriginCheckMW: wmhttp.OriginCheckWithSameOrigin(nil),
		SecurityMW:    wmhttp.SecurityHeaders(""),
		SessionMW:     wmhttp.SessionMiddleware(svc),
		RPCSessionMW:  wmhttp.OptionalSessionMiddleware(svc),
		CSRFMW:        wmhttp.CSRFMiddleware(),
		Attachment:    newAttachmentHandler(provider),
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return srv
}

func (a *attachmentE2EAccount) appendMessage(t *testing.T, raw string) uint32 {
	t.Helper()
	data, err := a.user.Append("INBOX", attachmentTestLiteral{Reader: strings.NewReader(raw), size: int64(len(raw))}, &imap.AppendOptions{})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return uint32(data.UID)
}

func (a *attachmentE2EAccount) uidValidity(t *testing.T) uint32 {
	t.Helper()
	status, err := a.user.Status("INBOX", &imap.StatusOptions{UIDValidity: true})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return status.UIDValidity
}

func (a *attachmentE2EAccount) cookies(req *http.Request) {
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieSession, Value: a.session.ID.String()})
}

func (a *attachmentE2EAccount) get(t *testing.T, srv *httptest.Server, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.cookies(req)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

// rpc posts one batch with the double-submit CSRF pair the SPA sends and
// returns the method responses, failing on any method-level problem.
func (a *attachmentE2EAccount) rpc(t *testing.T, srv *httptest.Server, calls string) [][3]json.RawMessage {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/rpc", strings.NewReader(`{"using":[],"method_calls":`+calls+`}`))
	if err != nil {
		t.Fatal(err)
	}
	a.cookies(req)
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieCSRF, Value: a.session.CSRFToken})
	req.Header.Set(wmhttp.HeaderCSRF, a.session.CSRFToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("rpc: %v", err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rpc status = %d body = %s", resp.StatusCode, body)
	}
	out := decodeMethodResponses(t, body)
	for _, call := range out {
		var problem struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(call[1], &problem); err == nil && strings.HasPrefix(problem.Type, "urn:phpanel:webmail:problem:") {
			t.Fatalf("rpc %s failed: %s", methodName(t, call), call[1])
		}
	}
	return out
}

func (a *attachmentE2EAccount) getSingleAttachment(t *testing.T, srv *httptest.Server, emailID string) methods.EmailAttachment {
	t.Helper()
	calls := a.rpc(t, srv, `[["Mailbox/get",{},"0"],["Email/get",{"ids":["`+emailID+`"],"properties":["attachments"]},"1"]]`)
	var got struct {
		List []struct {
			Attachments []methods.EmailAttachment `json:"attachments"`
		} `json:"list"`
		NotFound []string `json:"not_found"`
	}
	if err := json.Unmarshal(calls[1][1], &got); err != nil {
		t.Fatalf("decode Email/get: %v (%s)", err, calls[1][1])
	}
	if len(got.List) != 1 || len(got.List[0].Attachments) != 1 {
		t.Fatalf("Email/get = %s, want one message with one attachment", calls[1][1])
	}
	return got.List[0].Attachments[0]
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close() //nolint:errcheck // test cleanup
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return b
}

type attachmentTestLiteral struct {
	io.Reader
	size int64
}

func (l attachmentTestLiteral) Size() int64 { return l.size }

// base64Lines encodes s as a MIME base64 body with 76-column lines.
func base64Lines(s string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	var b strings.Builder
	for len(encoded) > 76 {
		b.WriteString(encoded[:76])
		b.WriteString("\r\n")
		encoded = encoded[76:]
	}
	b.WriteString(encoded)
	b.WriteString("\r\n")
	return b.String()
}

// attachmentTestIMAPCert returns a self-signed 127.0.0.1 certificate and
// a PEM file trusting it, so the test dials IMAP with full verification.
func attachmentTestIMAPCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "attachment-e2e"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	caFile := filepath.Join(t.TempDir(), "imap-ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	return cert, caFile
}
