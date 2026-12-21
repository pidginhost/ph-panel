package mailclient

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// lockedBuffer is written by the server goroutine and read by the test, so it
// needs its own mutex.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// syncedListFixture captures the IMAP wire trace so a test can assert the
// command order the client actually put on the connection.
type syncedListFixture struct {
	client  *MailClient
	mailbox string
	trace   *lockedBuffer
}

func newSyncedListFixture(t *testing.T) *syncedListFixture {
	return newSyncedListFixtureWithSession(t, nil)
}

func newSyncedListFixtureWithSession(
	t *testing.T,
	wrapSession func(imapserver.Session) imapserver.Session,
) *syncedListFixture {
	t.Helper()
	const (
		username = "user@example.test"
		password = "password"
		mailbox  = "INBOX"
	)

	memServer := imapmemserver.New()
	user := imapmemserver.NewUser(username, password)
	if err := user.Create(mailbox, nil); err != nil {
		t.Fatalf("Create(%q) = %v", mailbox, err)
	}
	memServer.AddUser(user)

	trace := &lockedBuffer{}
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			session := memServer.NewSession()
			if wrapSession != nil {
				return wrapSession(session), nil, nil
			}
			return session, nil, nil
		},
		InsecureAuth: true,
		DebugWriter:  trace,
		Caps: imap.CapSet{
			imap.CapIMAP4rev1: {},
		},
	})
	ln := newPipeListener()
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("imap server close: %v", err)
		}
		if err := <-serveErr; err != nil {
			t.Errorf("imap server serve: %v", err)
		}
	})

	imapClient := imapclient.New(ln.Dial(), nil)
	if err := imapClient.Login(username, password).Wait(); err != nil {
		t.Fatalf("Login().Wait() = %v", err)
	}
	t.Cleanup(func() { _ = imapClient.Close() })

	return &syncedListFixture{
		client:  &MailClient{imap: imapClient},
		mailbox: mailbox,
		trace:   trace,
	}
}

func (f *syncedListFixture) selectMailbox(t *testing.T) {
	t.Helper()
	if _, err := f.client.ListMessages(t.Context(), f.mailbox, ListMessagesOptions{}); err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
}

func TestListMessagesCanceledBeforeExaminePreservesSelection(t *testing.T) {
	f := newSyncedListFixture(t)
	f.selectMailbox(t)
	name, validity, ok := f.client.CurrentFolder()
	if !ok || name != f.mailbox || validity == 0 {
		t.Fatal("empty folder did not publish its UIDVALIDITY")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.client.ListMessages(ctx, f.mailbox, ListMessagesOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListMessages error = %v, want cancellation", err)
	}
	if got, uv, selected := f.client.CurrentFolder(); !selected || got != name || uv != validity {
		t.Fatalf("selection after cancellation = (%q, %d, %t), want (%q, %d, true)", got, uv, selected, name, validity)
	}
}

func TestListFoldersSyncsBeforeMailboxPublication(t *testing.T) {
	f := newSyncedListFixture(t)
	// Model the interval after EXAMINE has returned to MailClient but
	// before go-imap has published the selected mailbox.
	f.client.currentFolder = f.mailbox
	f.client.currentReadOnly = true
	f.client.currentUIDValidity = 1
	if _, err := f.client.ListFolders(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.trace.String(), "NOOP") {
		t.Fatal("folder counts read without flushing pending updates")
	}
}

func TestListFoldersSkipsSyncAfterFailedExamine(t *testing.T) {
	f := newSyncedListFixture(t)
	f.selectMailbox(t)
	// EXAMINE deselects the previous mailbox even if the new one is missing.
	if _, err := f.client.ListMessages(t.Context(), "Missing", ListMessagesOptions{}); err == nil {
		t.Fatal("EXAMINE of missing folder succeeded")
	}
	if _, _, selected := f.client.CurrentFolder(); selected {
		t.Fatal("failed EXAMINE left a folder selected")
	}
	if _, err := f.client.ListFolders(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.trace.String(), "NOOP") {
		t.Fatal("NOOP issued after failed EXAMINE deselected the mailbox")
	}
}

type stalledSelectedPollSession struct {
	imapserver.Session
	selected bool
	stalled  chan<- struct{}
	release  <-chan struct{}
	once     sync.Once
}

func (s *stalledSelectedPollSession) Select(mailbox string, options *imap.SelectOptions) (*imap.SelectData, error) {
	data, err := s.Session.Select(mailbox, options)
	if err == nil {
		s.selected = true
	}
	return data, err
}

func (s *stalledSelectedPollSession) Poll(w *imapserver.UpdateWriter, allowExpunge bool) error {
	if s.selected {
		s.once.Do(func() { close(s.stalled) })
		<-s.release
	}
	return s.Session.Poll(w, allowExpunge)
}

// TestListFoldersCancelsStalledSelectedMailboxSync proves that the extra NOOP
// does not strand a request or the MailClient mutex when a server stops
// answering after accepting the command.
func TestListFoldersCancelsStalledSelectedMailboxSync(t *testing.T) {
	stalled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once

	f := newSyncedListFixtureWithSession(t, func(session imapserver.Session) imapserver.Session {
		return &stalledSelectedPollSession{
			Session: session,
			stalled: stalled,
			release: release,
		}
	})
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	f.selectMailbox(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := f.client.ListFolders(ctx)
		result <- err
	}()

	// Both waits are on events; the budgets only bound a hang, so they are
	// sized for a loaded -race run rather than for the expected latency.
	select {
	case <-stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("ListFolders did not reach NOOP")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ListFolders error = %v, want context cancellation", err)
		}
	case <-time.After(10 * time.Second):
		releaseOnce.Do(func() { close(release) })
		_ = <-result
		t.Fatal("ListFolders did not abort stalled NOOP")
	}
	f.client.mu.Lock()
	defer f.client.mu.Unlock()
	if f.client.imap != nil {
		t.Fatal("canceled NOOP left the unusable IMAP connection attached")
	}
	if f.client.currentFolder != "" || f.client.currentUIDValidity != 0 || f.client.currentReadOnly {
		t.Fatal("canceled NOOP left the disconnected folder selected")
	}
}

// TestListFoldersSyncsSelectedMailboxFirst pins the fix for the stale sidebar
// counts. RFC 5819 lets a server answer LIST-STATUS for the *selected* mailbox
// from the view it has already reported to this session, so a delivery not yet
// announced on this connection is not counted. That is why Mailbox/get sat
// exactly one behind Email/query: Email/query issues a SEARCH, which makes the
// server flush the pending EXISTS first, while the folder listing did not.
//
// IMAP IDLE now runs on its own connection, so the RPC connection is told
// nothing about a delivery until it sends something. A NOOP is the cheap,
// standard way to flush pending untagged responses before counts are read.
func TestListFoldersSyncsSelectedMailboxFirst(t *testing.T) {
	f := newSyncedListFixture(t)
	f.selectMailbox(t)

	if _, err := f.client.ListFolders(context.Background()); err != nil {
		t.Fatalf("ListFolders: %v", err)
	}

	trace := f.trace.String()
	noopAt := strings.Index(trace, "NOOP")
	listAt := strings.LastIndex(trace, "LIST ")
	if noopAt < 0 {
		t.Fatalf("no NOOP issued before listing a selected mailbox; trace:\n%s", trace)
	}
	if listAt < 0 {
		t.Fatalf("no LIST in trace:\n%s", trace)
	}
	if noopAt > listAt {
		t.Error("NOOP came after LIST; pending updates would still be unread")
	}
}

// TestListFoldersSkipsSyncWithoutSelectedMailbox keeps the flush off the path
// that cannot benefit: with no mailbox selected there are no pending
// per-mailbox updates, and a NOOP would be a wasted round trip on every
// folder listing.
func TestListFoldersSkipsSyncWithoutSelectedMailbox(t *testing.T) {
	f := newSyncedListFixture(t)

	if _, err := f.client.ListFolders(context.Background()); err != nil {
		t.Fatalf("ListFolders: %v", err)
	}

	if strings.Contains(f.trace.String(), "NOOP") {
		t.Error("NOOP issued with no mailbox selected")
	}
}

// TestListMessagesCountsTheFolderItJustSelected switches folders before every
// listing. The IMAP client completes SELECT before it publishes the selected
// mailbox, so reading the count from there gave an empty page, or the page of
// the previous folder.
func TestListMessagesCountsTheFolderItJustSelected(t *testing.T) {
	f := newSyncedListFixture(t)
	if err := f.client.imap.Create("Empty", nil).Wait(); err != nil {
		t.Fatalf("Create: %v", err)
	}
	raw := []byte("Subject: hello\r\n\r\nbody\r\n")
	appendCmd := f.client.imap.Append(f.mailbox, int64(len(raw)), nil)
	if _, err := appendCmd.Write(raw); err != nil {
		t.Fatalf("Append write: %v", err)
	}
	if err := appendCmd.Close(); err != nil {
		t.Fatalf("Append close: %v", err)
	}
	if _, err := appendCmd.Wait(); err != nil {
		t.Fatalf("Append: %v", err)
	}

	listings := []struct {
		folder string
		count  int
	}{{"Empty", 0}, {f.mailbox, 1}}
	for i := range 500 {
		for _, listing := range listings {
			folder := listing.folder
			got, err := f.client.ListMessages(t.Context(), folder, ListMessagesOptions{})
			if err != nil {
				t.Fatalf("round %d: ListMessages(%q): %v", i, folder, err)
			}
			name, validity, selected := f.client.CurrentFolder()
			if !selected || name != folder || validity == 0 {
				t.Fatalf("round %d: selection after listing %q = (%q, %d, %t)", i, folder, name, validity, selected)
			}
			if len(got) != listing.count {
				t.Fatalf("round %d: ListMessages(%q) = %d messages, want %d", i, folder, len(got), listing.count)
			}
		}
	}
}
