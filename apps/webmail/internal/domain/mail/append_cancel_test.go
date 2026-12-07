package mail

import (
	"context"
	"errors"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

//go:linkname afterAppendCommandOpen github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.afterAppendCommandOpen
var afterAppendCommandOpen func()

//go:linkname afterAppendLiteralWrite github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.afterAppendLiteralWrite
var afterAppendLiteralWrite func()

//go:linkname afterAppendCommandClose github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.afterAppendCommandClose
var afterAppendCommandClose func()

//go:linkname writeAndCloseAppendCommand github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.writeAndCloseAppendCommand
func writeAndCloseAppendCommand(context.Context, func() error, interface {
	Write([]byte) (int, error)
	Close() error
}, []byte) (bool, error)

//go:linkname runAppendCommandLifecycle github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.runAppendCommandLifecycle
func runAppendCommandLifecycle(context.Context, func(), interface {
	Write([]byte) (int, error)
	Close() error
	Wait() (*imap.AppendData, error)
}, []byte) (bool, *imap.AppendData, error)

//go:linkname newAppendCommand github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.newAppendCommand
var newAppendCommand func(*imapclient.Client, string, int64, *imap.AppendOptions) interface {
	Write([]byte) (int, error)
	Close() error
	Wait() (*imap.AppendData, error)
}

type fakeAppendCommand struct {
	t      *testing.T
	ctx    context.Context
	wrote  []byte
	closed bool
}

func (f *fakeAppendCommand) Write(b []byte) (int, error) {
	f.wrote = append([]byte(nil), b...)
	return len(b), nil
}

func (f *fakeAppendCommand) Close() error {
	if !errors.Is(f.ctx.Err(), context.Canceled) {
		f.t.Fatalf("Close called before context cancellation")
	}
	f.closed = true
	return nil
}

type appendDataStrippingCommand struct {
	cmd interface {
		Write([]byte) (int, error)
		Close() error
		Wait() (*imap.AppendData, error)
	}
}

func (c appendDataStrippingCommand) Write(b []byte) (int, error) {
	return c.cmd.Write(b)
}

func (c appendDataStrippingCommand) Close() error {
	return c.cmd.Close()
}

func (c appendDataStrippingCommand) Wait() (*imap.AppendData, error) {
	_, err := c.cmd.Wait()
	return nil, err
}

type blockingCloseAppendCommand struct {
	ctx          context.Context
	closeStarted chan struct{}
	releaseClose chan struct{}
	closeOnce    sync.Once
	releaseOnce  sync.Once
	wrote        []byte
	closed       bool
}

func newBlockingCloseAppendCommand(t *testing.T, ctx context.Context) *blockingCloseAppendCommand {
	t.Helper()

	return &blockingCloseAppendCommand{
		ctx:          ctx,
		closeStarted: make(chan struct{}),
		releaseClose: make(chan struct{}),
	}
}

func (f *blockingCloseAppendCommand) Write(b []byte) (int, error) {
	f.wrote = append([]byte(nil), b...)
	return len(b), nil
}

func (f *blockingCloseAppendCommand) Close() error {
	f.closeOnce.Do(func() {
		close(f.closeStarted)
	})
	<-f.releaseClose
	f.closed = true
	return nil
}

func (f *blockingCloseAppendCommand) Wait() (*imap.AppendData, error) {
	return nil, f.ctx.Err()
}

func (f *blockingCloseAppendCommand) release() {
	f.releaseOnce.Do(func() {
		close(f.releaseClose)
	})
}

func TestAppendCommandCloseRunsWhenContextCancelsAfterWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	oldHook := afterAppendLiteralWrite
	afterAppendLiteralWrite = cancel
	t.Cleanup(func() {
		afterAppendLiteralWrite = oldHook
	})

	cmd := &fakeAppendCommand{t: t, ctx: ctx}
	wroteLiteral, err := writeAndCloseAppendCommand(ctx, func() error { return nil }, cmd, []byte("draft body"))
	if err != nil {
		t.Fatalf("writeAndCloseAppendCommand error: %v", err)
	}
	if !wroteLiteral {
		t.Fatal("writeAndCloseAppendCommand reported no literal write")
	}
	if string(cmd.wrote) != "draft body" {
		t.Fatalf("written literal: got %q, want %q", string(cmd.wrote), "draft body")
	}
	if !cmd.closed {
		t.Fatal("append command Close was not called after successful Write")
	}
}

func TestAppendCommandLifecycleDropsIMAPWhenContextCancelsDuringClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cmd := newBlockingCloseAppendCommand(t, ctx)
	dropCalled := make(chan struct{})
	var dropOnce sync.Once
	result := make(chan error, 1)

	go func() {
		wroteLiteral, data, err := runAppendCommandLifecycle(ctx, func() {
			dropOnce.Do(func() {
				close(dropCalled)
				cmd.release()
			})
		}, cmd, []byte("draft body"))
		if data != nil {
			result <- errors.New("runAppendCommandLifecycle returned append data after cancellation")
			return
		}
		if !wroteLiteral {
			result <- errors.New("runAppendCommandLifecycle reported no literal write")
			return
		}
		result <- err
	}()

	select {
	case <-cmd.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("append command Close did not start")
	}
	cancel()

	select {
	case <-dropCalled:
	case <-time.After(time.Second):
		t.Fatal("context cancellation did not drop the IMAP connection")
	}

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runAppendCommandLifecycle error: got %v, want context canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("runAppendCommandLifecycle blocked after context cancellation during Close")
	}
	if string(cmd.wrote) != "draft body" {
		t.Fatalf("written literal: got %q, want %q", string(cmd.wrote), "draft body")
	}
	if !cmd.closed {
		t.Fatal("append command Close did not return after IMAP drop")
	}
}

func TestAppendDraftDropsIMAPWhenContextCancelsDuringAppendClose(t *testing.T) {
	fixture := newAppendFixture(t)
	mc := fixture.client
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cmd := newBlockingCloseAppendCommand(t, ctx)
	oldFactory := newAppendCommand
	newAppendCommand = func(*imapclient.Client, string, int64, *imap.AppendOptions) interface {
		Write([]byte) (int, error)
		Close() error
		Wait() (*imap.AppendData, error)
	} {
		return cmd
	}
	t.Cleanup(func() {
		newAppendCommand = oldFactory
	})

	imapClient := mailClientIMAP(t, mc)
	result := make(chan appendDraftResult, 1)
	go func() {
		uid, uidvalidity, err := mc.AppendDraft(ctx, []byte("Message-ID: <draft-close@example.test>\r\n\r\ndraft body"))
		result <- appendDraftResult{uid: uid, uidvalidity: uidvalidity, err: err}
	}()

	select {
	case <-cmd.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("append command Close did not start")
	}
	cancel()

	select {
	case <-imapClient.Closed():
		cmd.release()
	case <-time.After(time.Second):
		cmd.release()
		t.Fatal("context cancellation did not drop the IMAP connection")
	}

	select {
	case got := <-result:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("AppendDraft error: got %v, want context canceled", got.err)
		}
		if got.uid != 0 || got.uidvalidity != 0 {
			t.Fatalf("AppendDraft IDs: got uid=%d uidvalidity=%d, want zeros on canceled append", got.uid, got.uidvalidity)
		}
	case <-time.After(time.Second):
		cmd.release()
		t.Fatal("AppendDraft blocked after context cancellation during Close")
	}
	if !mailClientIMAPIsNil(t, mc) {
		t.Fatal("mail client kept the IMAP connection after canceling during append Close")
	}
	fixture.requireDraftCount(0)
}

func TestAppendDraftDropsIMAPWhenContextCancelsBeforeAppendStarts(t *testing.T) {
	fixture := newAppendFixture(t)
	mc := fixture.client
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	oldOpenHook := afterAppendCommandOpen
	openCalls := 0
	afterAppendCommandOpen = func() {
		openCalls++
	}
	t.Cleanup(func() {
		afterAppendCommandOpen = oldOpenHook
	})

	uid, uidvalidity, err := mc.AppendDraft(ctx, []byte("Message-ID: <draft-1@example.test>\r\n\r\ndraft body"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("AppendDraft error: got %v, want context canceled", err)
	}
	if uid != 0 || uidvalidity != 0 {
		t.Fatalf("AppendDraft IDs: got uid=%d uidvalidity=%d, want zeros on canceled append", uid, uidvalidity)
	}
	if openCalls != 0 {
		t.Fatalf("append command opened despite pre-canceled context: %d", openCalls)
	}
	if !mailClientIMAPIsNil(t, mc) {
		t.Fatal("mail client kept the IMAP connection after pre-write cancellation")
	}
	fixture.requireDraftCount(0)
}

func TestAppendDraftDropsIMAPWhenContextCancelsAfterAppendOpenBeforeWrite(t *testing.T) {
	fixture := newAppendFixture(t)
	mc := fixture.client
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	oldOpenHook := afterAppendCommandOpen
	oldCloseHook := afterAppendCommandClose
	closeCalls := 0
	afterAppendCommandOpen = cancel
	afterAppendCommandClose = func() {
		closeCalls++
	}
	t.Cleanup(func() {
		afterAppendCommandOpen = oldOpenHook
		afterAppendCommandClose = oldCloseHook
	})

	uid, uidvalidity, err := mc.AppendDraft(ctx, []byte("Message-ID: <draft-2@example.test>\r\n\r\ndraft body"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("AppendDraft error: got %v, want context canceled", err)
	}
	if uid != 0 || uidvalidity != 0 {
		t.Fatalf("AppendDraft IDs: got uid=%d uidvalidity=%d, want zeros on canceled append", uid, uidvalidity)
	}
	if closeCalls != 0 {
		t.Fatalf("append command Close calls: got %d, want 0 before literal write", closeCalls)
	}
	if !mailClientIMAPIsNil(t, mc) {
		t.Fatal("mail client kept the IMAP connection after pre-write cancellation")
	}
	fixture.requireDraftCount(0)
}

func TestAppendDraftReturnsUIDWhenContextCancelsAfterWriteAndClose(t *testing.T) {
	fixture := newAppendFixture(t)
	mc := fixture.client
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	oldCloseHook := afterAppendCommandClose
	afterAppendCommandClose = cancel
	t.Cleanup(func() {
		afterAppendCommandClose = oldCloseHook
	})

	uid, uidvalidity, err := mc.AppendDraft(ctx, []byte("Message-ID: <draft-3@example.test>\r\n\r\ndraft body"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("AppendDraft error: got %v, want context canceled", err)
	}
	if uid == 0 {
		t.Fatal("AppendDraft returned zero UID after committed APPEND")
	}
	if uidvalidity == 0 {
		t.Fatal("AppendDraft returned zero UIDVALIDITY after committed APPEND")
	}
	if mailClientIMAPIsNil(t, mc) {
		t.Fatal("mail client dropped a valid IMAP connection after committed APPEND")
	}
	fixture.requireDraftCount(1)

	afterAppendCommandClose = oldCloseHook
	uid, uidvalidity, err = mc.AppendDraft(context.Background(), []byte("Message-ID: <draft-4@example.test>\r\n\r\nsecond draft body"))
	if err != nil {
		t.Fatalf("second AppendDraft on same connection: %v", err)
	}
	if uid == 0 || uidvalidity == 0 {
		t.Fatalf("second AppendDraft IDs: got uid=%d uidvalidity=%d, want nonzero values", uid, uidvalidity)
	}
	fixture.requireDraftCount(2)
}

func TestAppendDraftFallbackSearchHonorsLiveContextCancellation(t *testing.T) {
	blocker := newBlockingSearchSession()
	fixture := newAppendFixtureWithSession(t, func(sess imapserver.Session) imapserver.Session {
		blocker.Session = sess
		return blocker
	})
	mc := fixture.client
	oldFactory := newAppendCommand
	newAppendCommand = func(client *imapclient.Client, folder string, size int64, options *imap.AppendOptions) interface {
		Write([]byte) (int, error)
		Close() error
		Wait() (*imap.AppendData, error)
	} {
		return appendDataStrippingCommand{cmd: oldFactory(client, folder, size, options)}
	}
	t.Cleanup(func() {
		newAppendCommand = oldFactory
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Cleanup(blocker.release)

	result := make(chan appendDraftResult, 1)
	go func() {
		uid, uidvalidity, err := mc.AppendDraft(ctx, []byte("Message-ID: <draft-fallback-deadline@example.test>\r\n\r\ndraft body"))
		result <- appendDraftResult{uid: uid, uidvalidity: uidvalidity, err: err}
	}()

	select {
	case <-blocker.searchStarted:
	case got := <-result:
		t.Fatalf("AppendDraft returned before fallback search blocked: uid=%d uidvalidity=%d err=%v", got.uid, got.uidvalidity, got.err)
	case <-time.After(time.Second):
		t.Fatal("fallback search did not start")
	}
	cancel()

	select {
	case got := <-result:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("AppendDraft error: got %v, want context canceled", got.err)
		}
		if got.uid != 0 || got.uidvalidity != 0 {
			t.Fatalf("AppendDraft IDs: got uid=%d uidvalidity=%d, want zeros after live-context cancellation", got.uid, got.uidvalidity)
		}
	case <-time.After(time.Second):
		t.Fatal("AppendDraft ignored the live context cancellation during fallback search")
	}
	if !mailClientIMAPIsNil(t, mc) {
		t.Fatal("mail client kept the IMAP connection after fallback search cancellation")
	}
	fixture.requireDraftCount(1)
}

type appendFixture struct {
	t      *testing.T
	client *mailclient.MailClient
	user   *imapmemserver.User
	drafts string
}

type appendDraftResult struct {
	uid         uint32
	uidvalidity uint32
	err         error
}

func newAppendFixture(t *testing.T) *appendFixture {
	t.Helper()

	return newAppendFixtureWithSession(t, nil)
}

func newAppendFixtureWithSession(t *testing.T, wrapSession func(imapserver.Session) imapserver.Session) *appendFixture {
	t.Helper()

	const (
		username = "user@example.test"
		password = "password"
		drafts   = "Drafts"
	)

	memServer := imapmemserver.New()
	user := imapmemserver.NewUser(username, password)
	if err := user.Create(drafts, nil); err != nil {
		t.Fatalf("Create(%q) = %v", drafts, err)
	}
	memServer.AddUser(user)

	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			sess := memServer.NewSession()
			if wrapSession != nil {
				sess = wrapSession(sess)
			}
			return sess, nil, nil
		},
		InsecureAuth: true,
		Caps: imap.CapSet{
			imap.CapIMAP4rev1: {},
		},
	})
	ln := newPipeListener()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(ln)
	}()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("imap server close: %v", err)
		}
		if err := <-serveErr; err != nil {
			t.Errorf("imap server serve: %v", err)
		}
	})

	conn := ln.Dial()
	c := imapclient.New(conn, nil)
	if err := c.Login(username, password).Wait(); err != nil {
		t.Fatalf("Login().Wait() = %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close()
	})

	mc := &mailclient.MailClient{}
	setMailClientField(t, mc, "imap", c)
	setMailClientField(t, mc, "draftFolder", drafts)
	return &appendFixture{t: t, client: mc, user: user, drafts: drafts}
}

type blockingSearchSession struct {
	imapserver.Session

	searchStarted chan struct{}
	releaseSearch chan struct{}
	startOnce     sync.Once
	releaseOnce   sync.Once
}

func newBlockingSearchSession() *blockingSearchSession {
	return &blockingSearchSession{
		searchStarted: make(chan struct{}),
		releaseSearch: make(chan struct{}),
	}
}

func (s *blockingSearchSession) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error) {
	s.startOnce.Do(func() {
		close(s.searchStarted)
	})
	<-s.releaseSearch
	return s.Session.Search(kind, criteria, options)
}

func (s *blockingSearchSession) release() {
	s.releaseOnce.Do(func() {
		close(s.releaseSearch)
	})
}

func (f *appendFixture) requireDraftCount(want uint32) {
	f.t.Helper()

	status, err := f.user.Status(f.drafts, &imap.StatusOptions{NumMessages: true})
	if err != nil {
		f.t.Fatalf("Status(%q) = %v", f.drafts, err)
	}
	if status.NumMessages == nil {
		f.t.Fatal("Status returned nil NumMessages")
	}
	if *status.NumMessages != want {
		f.t.Fatalf("draft count: got %d, want %d", *status.NumMessages, want)
	}
}

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 1),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Dial() net.Conn {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client
	case <-l.closed:
		_ = client.Close()
		_ = server.Close()
		return client
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
	})
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return pipeAddr("imap-test")
}

type pipeAddr string

func (a pipeAddr) Network() string {
	return "pipe"
}

func (a pipeAddr) String() string {
	return string(a)
}

func setMailClientField(t *testing.T, mc *mailclient.MailClient, name string, value any) {
	t.Helper()

	field := reflect.ValueOf(mc).Elem().FieldByName(name)
	if !field.IsValid() {
		t.Fatalf("MailClient field %q does not exist", name)
	}
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(value))
}

func mailClientIMAPIsNil(t *testing.T, mc *mailclient.MailClient) bool {
	t.Helper()

	field := reflect.ValueOf(mc).Elem().FieldByName("imap")
	if !field.IsValid() {
		t.Fatal("MailClient field \"imap\" does not exist")
	}
	return field.IsNil()
}

func mailClientIMAP(t *testing.T, mc *mailclient.MailClient) *imapclient.Client {
	t.Helper()

	field := reflect.ValueOf(mc).Elem().FieldByName("imap")
	if !field.IsValid() {
		t.Fatal("MailClient field \"imap\" does not exist")
	}
	value := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface()
	client, ok := value.(*imapclient.Client)
	if !ok {
		t.Fatalf("MailClient field \"imap\" has type %T, want *imapclient.Client", value)
	}
	return client
}
