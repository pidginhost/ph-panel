package mailclient

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// idleFixture is an in-memory IMAP server that advertises IDLE, plus a
// connected client. Unlike fetchMessageFixture it does not log the client in:
// the watcher owns login so the test drives the real path.
type idleFixture struct {
	t       *testing.T
	user    *imapmemserver.User
	hooks   *idleServerHooks
	ln      *pipeListener
	mailbox string
	stop    func()
}

// stopServer shuts the fixture's IMAP server down mid-test so a watcher sees
// its connection die. Idempotent: the cleanup hook calls it too.
func (f *idleFixture) stopServer() {
	if f.stop != nil {
		f.stop()
	}
}

const (
	idleTestUser     = "user@example.test"
	idleTestPassword = "hunter2"
	idleTestMailbox  = "INBOX"
)

// idleServerHooks lets a test synchronize with the in-memory server instead
// of sleeping: deliveries wake every idling session, and each STATUS request
// is signalled on statuses as it arrives.
type idleServerHooks struct {
	mu       sync.Mutex
	idlers   map[chan struct{}]struct{}
	statuses chan struct{}
}

func newIdleServerHooks() *idleServerHooks {
	return &idleServerHooks{idlers: map[chan struct{}]struct{}{}, statuses: make(chan struct{}, 64)}
}

func (h *idleServerHooks) addIdler() chan struct{} {
	wake := make(chan struct{}, 1)
	h.mu.Lock()
	h.idlers[wake] = struct{}{}
	h.mu.Unlock()
	return wake
}

func (h *idleServerHooks) removeIdler(wake chan struct{}) {
	h.mu.Lock()
	delete(h.idlers, wake)
	h.mu.Unlock()
}

func (h *idleServerHooks) wakeIdlers() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for wake := range h.idlers {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// awaitStatusRequests waits until the server has received n STATUS commands
// in total since the fixture started.
func (h *idleServerHooks) awaitStatusRequests(t *testing.T, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		select {
		case <-h.statuses:
		case <-time.After(5 * time.Second):
			t.Fatalf("STATUS request %d of %d did not arrive", i, n)
		}
	}
}

// hookedIdleSession reports STATUS requests and replaces imapmemserver's
// IDLE loop. That loop only hears about updates queued after it registers,
// and the server sends the IDLE continuation before it does, so a delivery
// made right after the watcher starts could be held back until the next one.
// Polling the queue on entry and after every fixture delivery drops nothing.
type hookedIdleSession struct {
	imapserver.Session
	hooks *idleServerHooks
}

func (s *hookedIdleSession) Status(mailbox string, options *imap.StatusOptions) (*imap.StatusData, error) {
	select {
	case s.hooks.statuses <- struct{}{}:
	default:
	}
	return s.Session.Status(mailbox, options)
}

func (s *hookedIdleSession) Idle(w *imapserver.UpdateWriter, stop <-chan struct{}) error {
	wake := s.hooks.addIdler()
	defer s.hooks.removeIdler(wake)
	for {
		if err := s.Poll(w, true); err != nil {
			return err
		}
		select {
		case <-stop:
			return nil
		case <-wake:
		}
	}
}

func newIdleMemServer(t *testing.T, caps imap.CapSet) (*imapmemserver.User, *imapserver.Server, *idleServerHooks) {
	t.Helper()
	memServer := imapmemserver.New()
	user := imapmemserver.NewUser(idleTestUser, idleTestPassword)
	if err := user.Create(idleTestMailbox, nil); err != nil {
		t.Fatalf("Create(%q) = %v", idleTestMailbox, err)
	}
	memServer.AddUser(user)

	hooks := newIdleServerHooks()
	return user, imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &hookedIdleSession{Session: memServer.NewSession(), hooks: hooks}, nil, nil
		},
		InsecureAuth: true,
		Caps:         caps,
	}), hooks
}

func newIdleFixture(t *testing.T) *idleFixture {
	t.Helper()
	return newIdleFixtureWithCaps(t, imap.CapSet{
		imap.CapIMAP4rev1: {},
		imap.CapIdle:      {},
	})
}

func newIdleFixtureWithCaps(t *testing.T, caps imap.CapSet) *idleFixture {
	t.Helper()
	user, server, hooks := newIdleMemServer(t, caps)
	ln := newPipeListener()
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()
	stop := sync.OnceFunc(func() {
		_ = server.Close()
		_ = <-serveErr
	})
	t.Cleanup(stop)

	return &idleFixture{t: t, user: user, hooks: hooks, ln: ln, mailbox: idleTestMailbox, stop: stop}
}

// tlsIdleFixture serves the same in-memory mailbox over implicit TLS so the
// production constructor's dial, root-CA verification and login path are
// exercised rather than stubbed.
type tlsIdleFixture struct {
	*idleFixture
	host   string
	port   string
	caFile string
}

func newTLSIdleFixture(t *testing.T) *tlsIdleFixture {
	t.Helper()
	cert, caFile := selfSignedLocalCert(t)
	user, server, hooks := newIdleMemServer(t, imap.CapSet{
		imap.CapIMAP4rev1: {},
		imap.CapIdle:      {},
	})
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln := tls.NewListener(tcpLn, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()
	stop := sync.OnceFunc(func() {
		_ = server.Close()
		_ = <-serveErr
	})
	t.Cleanup(stop)

	host, port, err := net.SplitHostPort(tcpLn.Addr().String())
	if err != nil {
		t.Fatalf("split listener address: %v", err)
	}
	return &tlsIdleFixture{
		idleFixture: &idleFixture{t: t, user: user, hooks: hooks, mailbox: idleTestMailbox, stop: stop},
		host:        host,
		port:        port,
		caFile:      caFile,
	}
}

// selfSignedLocalCert returns a 127.0.0.1 server certificate plus the PEM file
// that trusts it. The certificate is its own root, so the same PEM works as
// Config.RootCAFile -- no InsecureTLS anywhere in the test.
func selfSignedLocalCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "idle-watcher-test"},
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
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	path := filepath.Join(t.TempDir(), "idle-ca.pem")
	if err := os.WriteFile(path, certPEM, 0o600); err != nil {
		t.Fatalf("write CA file: %v", err)
	}
	cert, err := tls.X509KeyPair(certPEM, mustMarshalECKey(t, key))
	if err != nil {
		t.Fatalf("build key pair: %v", err)
	}
	return cert, path
}

func mustMarshalECKey(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// deliver appends a message and wakes every idling session, so the update
// reaches an IDLE connection whether or not its server loop has started.
func (f *idleFixture) deliver(subject string) {
	f.t.Helper()
	raw := []byte("From: s@example.test\nTo: " + idleTestUser + "\nSubject: " + subject + "\n\nbody\n")
	if _, err := f.user.Append(f.mailbox, newSizedLiteral(raw), &imap.AppendOptions{}); err != nil {
		f.t.Fatalf("Append: %v", err)
	}
	f.hooks.wakeIdlers()
}

// TestIdleWatcherPublishesOnDelivery is the missing publisher.
//
// Everything downstream of IdleBroker already worked and was verified against
// the live deployment -- SSE opens, the hello frame carries the right mailbox,
// the SPA consumes mailbox_changed -- but nothing in production ever called
// IdleBroker.Publish, so a delivery produced no event and the inbox only
// updated on a manual reload. This drives a real IMAP server, delivers a real
// message to an idling connection, and asserts the broker sees it.
func TestIdleWatcherPublishesOnDelivery(t *testing.T) {
	f := newIdleFixture(t)
	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(4)
	defer unsubscribe()

	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: f.mailbox,
		Broker: broker,
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(f.ln.Dial(), opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return c.Login(idleTestUser, idleTestPassword).Wait()
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Errorf("Close idle watcher: %v", err)
		}
	}()

	f.deliver("first")

	select {
	case ev := <-events:
		if ev.Folder != f.mailbox {
			t.Errorf("folder = %q, want %q", ev.Folder, f.mailbox)
		}
		if ev.Counts.Exists == 0 {
			t.Errorf("Exists = 0, want the delivered message counted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no idle event published within 5s")
	}
}

// TestIdleWatcherPublishesEachDelivery keeps the watcher live across events:
// go-imap restarts IDLE internally, and a watcher that stopped after the first
// unilateral update would look fine in a single-message test.
func TestIdleWatcherPublishesEachDelivery(t *testing.T) {
	f := newIdleFixture(t)
	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(8)
	defer unsubscribe()

	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: f.mailbox,
		Broker: broker,
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(f.ln.Dial(), opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return c.Login(idleTestUser, idleTestPassword).Wait()
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Errorf("Close idle watcher: %v", err)
		}
	}()

	for i, subject := range []string{"one", "two", "three"} {
		f.deliver(subject)
		select {
		case ev := <-events:
			if ev.Counts.Exists == 0 {
				t.Errorf("delivery %d: Exists = 0", i+1)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("delivery %d: no idle event within 5s", i+1)
		}
	}
}

// TestIdleWatcherCloseIsIdempotent covers the shutdown path: the manager may
// close a watcher that already ended on its own.
func TestIdleWatcherCloseIsIdempotent(t *testing.T) {
	f := newIdleFixture(t)
	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: f.mailbox,
		Broker: NewIdleBroker(),
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(f.ln.Dial(), opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return c.Login(idleTestUser, idleTestPassword).Wait()
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestIdleWatcherCloseDoesNotWaitForLogout keeps watcher teardown bounded when
// an IMAP server acknowledges IDLE but stops responding. Watcher connections
// are disposable; Close must drop the socket instead of waiting for a tagged
// IDLE completion or LOGOUT response.
func TestIdleWatcherCloseDoesNotWaitForLogout(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	serverDone := make(chan struct{})
	var serverErr error
	go func() {
		defer close(serverDone)
		defer func() { _ = serverConn.Close() }()
		if _, serverErr = serverConn.Write([]byte("* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n")); serverErr != nil {
			return
		}
		reader := bufio.NewReader(serverConn)
		selectTag, err := readIMAPCommand(reader, "EXAMINE")
		if err != nil {
			serverErr = err
			return
		}
		if _, serverErr = fmt.Fprintf(serverConn, "* 0 EXISTS\r\n%s OK [READ-ONLY] selected\r\n", selectTag); serverErr != nil {
			return
		}
		if _, serverErr = readIMAPCommand(reader, "IDLE"); serverErr != nil {
			return
		}
		if _, serverErr = serverConn.Write([]byte("+ idling\r\n")); serverErr != nil {
			return
		}
		for {
			if _, serverErr = reader.ReadString('\n'); serverErr != nil {
				return
			}
		}
	}()
	stopServer := sync.OnceFunc(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
		<-serverDone
	})
	defer stopServer()

	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: idleTestMailbox,
		Broker: NewIdleBroker(),
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(clientConn, opts), nil
		},
		Login: func(*imapclient.Client) error { return nil },
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}

	closeResult := make(chan error, 1)
	go func() { closeResult <- w.Close() }()
	select {
	case err := <-closeResult:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(time.Second):
		stopServer()
		_ = <-closeResult
		t.Fatal("Close waited for an unresponsive IMAP server")
	}
}

// TestStartIdleWatcherRejectsIncompleteConfig fails fast rather than starting a
// goroutine that can never publish.
func TestStartIdleWatcherRejectsIncompleteConfig(t *testing.T) {
	if _, err := StartIdleWatcher(IdleWatcherConfig{Folder: "INBOX"}); err == nil {
		t.Fatal("want error when Broker and Dial are missing")
	}
}

type retainedLoginSecret [4096]byte

func watcherWithLoginSecret(t *testing.T, f *idleFixture) (*IdleWatcher, weak.Pointer[retainedLoginSecret]) {
	t.Helper()
	secret := &retainedLoginSecret{}
	secretRef := weak.Make(secret)
	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: f.mailbox,
		Broker: NewIdleBroker(),
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(f.ln.Dial(), opts), nil
		},
		Login: func(c *imapclient.Client) error {
			err := c.Login(idleTestUser, idleTestPassword).Wait()
			runtime.KeepAlive(secret)
			return err
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	return w, secretRef
}

// TestIdleWatcherDoesNotRetainLoginClosure keeps callback-scoped credentials
// out of the long-lived unilateral-data handler. The production Login closure
// can reach the decrypted session password and must become unreachable once
// authentication finishes, even while the watcher remains active.
func TestIdleWatcherDoesNotRetainLoginClosure(t *testing.T) {
	f := newIdleFixture(t)
	w, secretRef := watcherWithLoginSecret(t, f)
	defer func() { _ = w.Close() }()

	for range 20 {
		runtime.GC()
		if secretRef.Value() == nil {
			runtime.KeepAlive(w)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	runtime.KeepAlive(w)
	t.Fatal("watcher retained its Login closure after authentication")
}

func readIMAPCommand(r *bufio.Reader, want string) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.EqualFold(fields[1], want) {
		return "", fmt.Errorf("command = %q, want %s", strings.TrimSpace(line), want)
	}
	return fields[0], nil
}

func serveUnchangedPollMailbox(conn net.Conn, statusRequests chan<- struct{}) error {
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n")); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	loginTag, err := readIMAPCommand(reader, "LOGIN")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "%s OK [CAPABILITY IMAP4rev1] logged in\r\n", loginTag); err != nil {
		return err
	}
	selectTag, err := readIMAPCommand(reader, "EXAMINE")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "* 1 EXISTS\r\n* OK [UIDNEXT 2] next UID\r\n%s OK [READ-ONLY] selected\r\n", selectTag); err != nil {
		return err
	}
	for {
		statusTag, err := readIMAPCommand(reader, "STATUS")
		if err != nil {
			return err
		}
		select {
		case statusRequests <- struct{}{}:
		default:
		}
		if _, err := fmt.Fprintf(conn, "* STATUS %q (MESSAGES 1 UNSEEN 1 UIDNEXT 2)\r\n%s OK status\r\n", idleTestMailbox, statusTag); err != nil {
			return err
		}
	}
}

func serveIdleStartup(conn net.Conn, stallCommand string, stalled chan<- struct{}, release <-chan struct{}) error {
	defer func() { _ = conn.Close() }()
	capabilities := "IMAP4rev1 IDLE"
	if stallCommand == "STATUS" {
		capabilities = "IMAP4rev1"
	}
	if _, err := fmt.Fprintf(conn, "* OK [CAPABILITY %s] ready\r\n", capabilities); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	loginTag, err := readIMAPCommand(reader, "LOGIN")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "%s OK [CAPABILITY %s] logged in\r\n", loginTag, capabilities); err != nil {
		return err
	}
	selectTag, err := readIMAPCommand(reader, "EXAMINE")
	if err != nil {
		return err
	}
	if stallCommand == "EXAMINE" {
		close(stalled)
		<-release
		return nil
	}
	if _, err := fmt.Fprintf(conn, "* 0 EXISTS\r\n%s OK [READ-ONLY] selected\r\n", selectTag); err != nil {
		return err
	}
	if _, err := readIMAPCommand(reader, stallCommand); err != nil {
		return err
	}
	close(stalled)
	<-release
	return nil
}

// TestStartIdleWatcherContextCancelsStalledStartup proves a server that accepts
// LOGIN but stalls EXAMINE, the initial STATUS, or IDLE cannot strand the
// supervisor past its dial deadline.
func TestStartIdleWatcherContextCancelsStalledStartup(t *testing.T) {
	for _, stallCommand := range []string{"EXAMINE", "STATUS", "IDLE"} {
		t.Run(stallCommand, func(t *testing.T) {
			testStartIdleWatcherContextCancellation(t, stallCommand)
		})
	}
}

func testStartIdleWatcherContextCancellation(t *testing.T, stallCommand string) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	stalled := make(chan struct{})
	releaseServer := make(chan struct{})
	serverDone := make(chan struct{})
	var serverErr error
	go func() {
		defer close(serverDone)
		serverErr = serveIdleStartup(serverConn, stallCommand, stalled, releaseServer)
	}()
	stopServer := sync.OnceFunc(func() {
		close(releaseServer)
		_ = clientConn.Close()
		<-serverDone
	})
	defer stopServer()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := startIdleWatcher(ctx, IdleWatcherConfig{
			Folder:       idleTestMailbox,
			Broker:       NewIdleBroker(),
			PollInterval: time.Millisecond,
			Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
				return imapclient.New(clientConn, opts), nil
			},
			Login: func(c *imapclient.Client) error {
				return loginWithContext(ctx, c, idleTestUser, idleTestPassword)
			},
		})
		result <- err
	}()

	select {
	case <-stalled:
	case <-serverDone:
		t.Fatalf("scripted IMAP server: %v", serverErr)
	case <-time.After(5 * time.Second):
		t.Fatalf("watcher did not reach %s", stallCommand)
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("StartIdleWatcher error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("StartIdleWatcher did not abort stalled %s", stallCommand)
	}
}

// TestIdleWatcherDoneClosesOnConnectionLoss pins the signal the watcher
// manager supervises on. A dropped IMAP connection must be observable, or a
// watcher silently stops publishing and the SPA goes back to updating only on
// a manual reload -- the exact failure the watcher exists to fix.
func TestIdleWatcherDoneClosesOnConnectionLoss(t *testing.T) {
	f := newIdleFixture(t)
	var conn net.Conn
	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder: f.mailbox,
		Broker: NewIdleBroker(),
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			conn = f.ln.Dial()
			return imapclient.New(conn, opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return c.Login(idleTestUser, idleTestPassword).Wait()
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	select {
	case <-w.Done():
		t.Fatal("Done closed while the connection was still up")
	default:
	}

	_ = conn.Close()

	select {
	case <-w.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not close after the connection dropped")
	}
}

// TestDialIdleWatcherOverTLS drives the production constructor: implicit TLS
// with a pinned root, a PasswordSource-supplied credential, EXAMINE and IDLE.
// The injected-Dial tests above cannot catch a broken TLS or login path.
func TestDialIdleWatcherOverTLS(t *testing.T) {
	f := newTLSIdleFixture(t)
	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(4)
	defer unsubscribe()

	revealed := 0
	cfg := Config{
		IMAPHost: f.host,
		IMAPPort: f.port,
		Username: idleTestUser,
		PasswordSource: func(_ context.Context, use func(string) error) error {
			revealed++
			return use(idleTestPassword)
		},
		RootCAFile: f.caFile,
	}

	w, err := DialIdleWatcher(context.Background(), cfg, f.mailbox, broker)
	if err != nil {
		t.Fatalf("DialIdleWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()
	if revealed != 1 {
		t.Fatalf("password revealed %d times, want exactly 1", revealed)
	}

	f.deliver("tls probe")

	select {
	case ev := <-events:
		if ev.Folder != f.mailbox {
			t.Errorf("folder = %q, want %q", ev.Folder, f.mailbox)
		}
		if ev.Counts.Exists == 0 {
			t.Error("Exists = 0, want the delivered message counted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no idle event published within 5s")
	}
}

// TestDialIdleWatcherRejectsMissingCredentials keeps the production
// constructor fail-closed: a watcher with no way to authenticate must not
// reach the network.
func TestDialIdleWatcherRejectsMissingCredentials(t *testing.T) {
	cfg := Config{IMAPHost: "127.0.0.1", IMAPPort: "993"}
	if _, err := DialIdleWatcher(context.Background(), cfg, "INBOX", NewIdleBroker()); err == nil {
		t.Fatal("want an error when neither Password nor PasswordSource is set")
	}
}

// pollClient dials, logs in, EXAMINEs the fixture mailbox and takes the same
// STATUS baseline as the production fallback. It installs no unilateral-data
// handler, so anything the broker sees came from the poll loop.
func (f *idleFixture) pollClient() (*imapclient.Client, IdleCounts) {
	f.t.Helper()
	c := imapclient.New(f.ln.Dial(), &imapclient.Options{})
	if err := c.Login(idleTestUser, idleTestPassword).Wait(); err != nil {
		f.t.Fatalf("login: %v", err)
	}
	_, err := c.Select(f.mailbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		f.t.Fatalf("examine %q: %v", f.mailbox, err)
	}
	baseline, err := pollStatus(c, f.mailbox)
	if err != nil {
		f.t.Fatalf("status %q: %v", f.mailbox, err)
	}
	return c, baseline
}

// TestIdlePollFallbackDecision pins which servers get the polling path.
// imapserver advertises IDLE unconditionally for authenticated IMAP4rev1
// connections, so the in-memory fixture cannot present a server without it;
// the decision is tested here and the loop it selects is tested below.
func TestIdlePollFallbackDecision(t *testing.T) {
	tests := []struct {
		name string
		caps imap.CapSet
		want bool
	}{
		{name: "idle advertised", caps: imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIdle: {}}, want: false},
		{name: "no idle", caps: imap.CapSet{imap.CapIMAP4rev1: {}}, want: true},
		{name: "rev2 implies idle", caps: imap.CapSet{imap.CapIMAP4rev2: {}}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := idlePollFallback(tc.caps); got != tc.want {
				t.Errorf("idlePollFallback = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestIdleWatcherPollPublishesStatusChanges covers the fallback loop. Falling
// through to nothing on a server without IDLE would leave the SPA on
// reload-only updates with no sign anything is wrong.
func TestIdleWatcherPollPublishesStatusChanges(t *testing.T) {
	f := newIdleFixture(t)
	client, baseline := f.pollClient()
	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(4)
	defer unsubscribe()

	w := startPollWatcher(client, IdleWatcherConfig{
		Folder:       f.mailbox,
		Broker:       broker,
		PollInterval: 20 * time.Millisecond,
	}, baseline)
	defer func() { _ = w.Close() }()

	f.deliver("polled")

	select {
	case ev := <-events:
		if ev.Folder != f.mailbox {
			t.Errorf("folder = %q, want %q", ev.Folder, f.mailbox)
		}
		if ev.Counts.Exists != 1 {
			t.Errorf("Exists = %d, want 1", ev.Counts.Exists)
		}
		if ev.Counts.UIDNext != 2 {
			t.Errorf("UIDNext = %d, want 2", ev.Counts.UIDNext)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no polled STATUS event published within 5s")
	}
}

// TestIdleWatcherPollPublishesOnlyOnChange keeps the fallback from becoming a
// per-tick event firehose: an unchanged mailbox must stay silent, or the SPA
// refetches its thread list forever. It also pins the STATUS baseline, without
// which the very first tick reports a change that never happened.
func TestIdleWatcherPollPublishesOnlyOnChange(t *testing.T) {
	f := newIdleFixture(t)
	client, baseline := f.pollClient()
	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(4)
	defer unsubscribe()

	w := startPollWatcher(client, IdleWatcherConfig{
		Folder:       f.mailbox,
		Broker:       broker,
		PollInterval: 20 * time.Millisecond,
	}, baseline)
	defer func() { _ = w.Close() }()

	// The baseline plus three ticks: the poller sends a STATUS only after it
	// has compared, and published or not, the previous answer, so the first
	// two tick results have been handled once the fourth request arrives.
	f.hooks.awaitStatusRequests(t, 4)
	select {
	case ev := <-events:
		t.Fatalf("published %+v with no mailbox change", ev)
	default:
	}
}

// TestIdleWatcherPollSeedsUnseenCount keeps an existing unread mailbox from
// looking like a new change. EXAMINE has no unseen count, so the production
// fallback must take a full STATUS baseline before starting its poll loop.
func TestIdleWatcherPollSeedsUnseenCount(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	statusRequests := make(chan struct{}, 8)
	serverDone := make(chan struct{})
	var serverErr error
	go func() {
		defer close(serverDone)
		serverErr = serveUnchangedPollMailbox(serverConn, statusRequests)
	}()
	stopServer := sync.OnceFunc(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
		<-serverDone
	})
	defer stopServer()

	broker := NewIdleBroker()
	events, unsubscribe := broker.Subscribe(4)
	defer unsubscribe()
	w, err := StartIdleWatcher(IdleWatcherConfig{
		Folder:       idleTestMailbox,
		Broker:       broker,
		PollInterval: 20 * time.Millisecond,
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			return imapclient.New(clientConn, opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return c.Login(idleTestUser, idleTestPassword).Wait()
		},
	})
	if err != nil {
		t.Fatalf("StartIdleWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// The baseline plus two ticks: the third request is sent only after the
	// poller has compared the first tick's answer against the baseline.
	for sample := 1; sample <= 3; sample++ {
		select {
		case <-statusRequests:
		case <-serverDone:
			t.Fatalf("scripted IMAP server: %v", serverErr)
		case <-time.After(5 * time.Second):
			t.Fatalf("STATUS sample %d did not arrive", sample)
		}
	}
	select {
	case ev := <-events:
		t.Fatalf("published %+v for mail that existed before startup", ev)
	default:
	}
}

// TestIdleWatcherPollCloseInterruptsStatus keeps shutdown bounded when a mail
// server accepts STATUS but never sends its response.
func TestIdleWatcherPollCloseInterruptsStatus(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	statusStarted := make(chan struct{})
	releaseServer := make(chan struct{})
	serverDone := make(chan struct{})
	var serverErr error
	go func() {
		defer close(serverDone)
		defer func() { _ = serverConn.Close() }()
		if _, serverErr = serverConn.Write([]byte("* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")); serverErr != nil {
			return
		}
		if _, serverErr = readIMAPCommand(bufio.NewReader(serverConn), "STATUS"); serverErr != nil {
			return
		}
		close(statusStarted)
		<-releaseServer
	}()
	stopServer := sync.OnceFunc(func() {
		close(releaseServer)
		_ = serverConn.Close()
		<-serverDone
	})
	defer stopServer()

	client := imapclient.New(clientConn, &imapclient.Options{})
	w := startPollWatcher(client, IdleWatcherConfig{
		Folder:       idleTestMailbox,
		Broker:       NewIdleBroker(),
		PollInterval: time.Millisecond,
	}, IdleCounts{})

	select {
	case <-statusStarted:
	case <-serverDone:
		t.Fatalf("scripted IMAP server: %v", serverErr)
	case <-time.After(time.Second):
		t.Fatal("poller did not issue STATUS")
	}

	closeResult := make(chan error, 1)
	go func() { closeResult <- w.Close() }()
	select {
	case err := <-closeResult:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		stopServer()
		_ = <-closeResult
		t.Fatal("Close blocked on the in-flight STATUS command")
	}
}

// TestIdleWatcherPollStopsWhenConnectionDies pins the supervisor's handle on
// the fallback path: a poller whose connection died must report Done rather
// than sit in a loop failing every tick.
func TestIdleWatcherPollStopsWhenConnectionDies(t *testing.T) {
	f := newIdleFixture(t)
	client, baseline := f.pollClient()
	w := startPollWatcher(client, IdleWatcherConfig{
		Folder:       f.mailbox,
		Broker:       NewIdleBroker(),
		PollInterval: 20 * time.Millisecond,
	}, baseline)
	defer func() { _ = w.Close() }()

	f.stopServer()

	select {
	case <-w.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done did not close after the connection dropped")
	}
}
