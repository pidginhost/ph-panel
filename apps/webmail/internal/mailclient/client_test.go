package mailclient

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// TestLoginWithContextAbortsOnCancel drives loginWithContext against a
// server that greets then never answers LOGIN, proving the ctx deadline
// unblocks the command instead of hanging forever.
func TestLoginWithContextAbortsOnCancel(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	go func() {
		_, _ = serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev2 AUTH=PLAIN] ready\r\n"))
		_, _ = io.Copy(io.Discard, serverConn) // swallow LOGIN, never reply
	}()

	c := imapclient.New(clientConn, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := loginWithContext(ctx, c, "user", "pass")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("loginWithContext did not abort promptly: %v", elapsed)
	}
}

func TestSMTPCancelWaitsForTransientPasswordUseToFinish(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	previousDial := dialSMTPContext
	dialSMTPContext = func(context.Context, string, string) (net.Conn, error) {
		return clientConn, nil
	}
	t.Cleanup(func() {
		dialSMTPContext = previousDial
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_, _ = io.Copy(io.Discard, serverConn)
	}()

	sourceReturned := make(chan struct{})
	mc := &MailClient{cfg: Config{
		SMTPHost: "smtp.example.com",
		SMTPPort: "587",
		Username: "user@example.com",
		PasswordSource: func(_ context.Context, use func(string) error) error {
			defer close(sourceReturned)
			return use("secret")
		},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := mc.smtpSend(ctx, []string{"recipient@example.com"}, []byte("body"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("smtpSend error = %v, want context deadline", err)
	}
	select {
	case <-sourceReturned:
	case <-time.After(time.Second):
		t.Fatal("password source did not return after SMTP use was reaped")
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("SMTP connection remained open after cancellation")
	}
}

func TestPasswordSourceRejectsEmptyPasswordBeforeUse(t *testing.T) {
	cfg := Config{PasswordSource: func(_ context.Context, use func(string) error) error {
		return use("")
	}}
	used := false
	err := cfg.withPassword(context.Background(), func(string) error {
		used = true
		return nil
	})
	if err == nil {
		t.Fatal("empty password source succeeded")
	}
	if used {
		t.Fatal("empty password reached credential consumer")
	}
}

func TestIsAuthenticationErrorRequiresIMAPRejection(t *testing.T) {
	authErr := fmt.Errorf("imap login: %w", &imap.Error{
		Type: imap.StatusResponseTypeNo,
		Code: imap.ResponseCodeAuthenticationFailed,
		Text: "credentials rejected",
	})
	if !IsAuthenticationError(authErr) {
		t.Fatal("typed IMAP authentication rejection was not recognized")
	}
	if IsAuthenticationError(errors.New("tls authentication failed")) {
		t.Fatal("non-IMAP error was classified as a credential rejection")
	}
}

func TestLoginWithContextAbortsWhenCommandWriteBlocks(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	c := imapclient.New(clientConn, nil)
	greeted := make(chan struct{})
	go func() {
		_, _ = serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev2 AUTH=PLAIN] ready\r\n"))
		close(greeted)
	}()
	select {
	case <-greeted:
	case <-time.After(time.Second):
		t.Fatal("server greeting was not delivered")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- loginWithContext(ctx, c, "user", "pass")
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want context.DeadlineExceeded, got %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = c.Close()
		t.Fatal("loginWithContext did not abort a blocked LOGIN write")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("loginWithContext did not abort promptly: %v", elapsed)
	}
}

func TestFetchMessageMarkSeenFalseUsesBodyPeek(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte("From: a@example.test\nTo: b@example.test\nSubject: peek\n\nbody\n"))

	fixture.requireUnseen(1)
	if _, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false); err != nil {
		t.Fatalf("FetchMessage(markSeen=false) = %v", err)
	}
	fixture.requireUnseen(1)

	if _, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, true); err != nil {
		t.Fatalf("FetchMessage(markSeen=true) = %v", err)
	}
	fixture.requireUnseen(0)
}

func TestFetchMessageAttachmentExtractionUsesUserVisibleParts(t *testing.T) {
	tests := []struct {
		name      string
		fixture   string
		wantNames []string
	}{
		{
			name:    "plain text",
			fixture: "01-plain.eml",
		},
		{
			name:    "multipart alternative",
			fixture: "02-multipart-alt.eml",
		},
		{
			name:      "normal attachment",
			fixture:   "03-multipart-mixed-attachment.eml",
			wantNames: []string{"note.txt"},
		},
		{
			name:    "related inline image",
			fixture: "04-multipart-related-inline.eml",
		},
		{
			name:    "smime signed",
			fixture: "05-multipart-signed-smime.eml",
		},
		{
			name:    "delivery status report",
			fixture: "06-delivery-status-report.eml",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newFetchMessageFixture(t)
			uid := fixture.appendMessage(readMessageFixture(t, tt.fixture))

			msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
			if err != nil {
				t.Fatalf("FetchMessage(%s) = %v", tt.fixture, err)
			}
			if got := attachmentFilenames(msg.Attachments); !slices.Equal(got, tt.wantNames) {
				t.Fatalf("attachments: got %v, want %v", got, tt.wantNames)
			}
		})
	}
}

func TestFetchMessageFallsBackToRawBodyOnMultipartReadError(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	raw := []byte("From: a@example.test\r\nTo: b@example.test\r\nSubject: broken\r\nContent-Type: multipart/mixed; boundary=\"\"\r\n\r\n--\r\n")
	uid := fixture.appendMessage(raw)

	msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
	if err != nil {
		t.Fatalf("FetchMessage() = %v", err)
	}
	if msg.Body != string(raw) {
		t.Fatalf("Body = %q, want raw body section %q", msg.Body, string(raw))
	}
	if msg.HTML != "" {
		t.Fatalf("HTML = %q, want empty fallback HTML", msg.HTML)
	}
	if len(msg.Attachments) != 0 {
		t.Fatalf("Attachments = %+v, want none on raw fallback", msg.Attachments)
	}
}

func TestParseDisplayPartsPreservesFetchMessageSemantics(t *testing.T) {
	raw := []byte("From: a@example.test\r\n" +
		"To: b@example.test\r\n" +
		"References: <top-1@example.test> <top-2@example.test>\r\n" +
		"Content-Type: multipart/mixed; boundary=OUTER\r\n\r\n" +
		"--OUTER\r\n" +
		"Content-Type: text/plain\r\n\r\n" +
		"plain first\r\n" +
		"--OUTER\r\n" +
		"Content-Type: text/plain\r\n\r\n" +
		"plain second\r\n" +
		"--OUTER\r\n" +
		"References: <nested@example.test>\r\n" +
		"Content-Type: multipart/alternative; boundary=ALT\r\n\r\n" +
		"--ALT\r\n" +
		"Content-Type: text/html\r\n\r\n" +
		"<p>html first</p>\r\n" +
		"--ALT\r\n" +
		"Content-Type: text/html\r\n\r\n" +
		"<p>html second</p>\r\n" +
		"--ALT--\r\n" +
		"--OUTER\r\n" +
		"Content-Type: text/calendar; name=\"invite.ics\"\r\n" +
		"Content-Disposition: inline; filename=\"invite.ics\"\r\n\r\n" +
		"BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n" +
		"--OUTER--\r\n")

	parts, err := parseDisplayParts(raw)
	if err != nil {
		t.Fatalf("parseDisplayParts() = %v", err)
	}

	if parts.Body != "plain first" {
		t.Fatalf("Body = %q, want first text/plain part", parts.Body)
	}
	if parts.HTML != "<p>html first</p>" {
		t.Fatalf("HTML = %q, want first text/html part", parts.HTML)
	}
	wantRefs := []string{"<top-1@example.test>", "<top-2@example.test>"}
	if !slices.Equal(parts.References, wantRefs) {
		t.Fatalf("References = %v, want top-level %v", parts.References, wantRefs)
	}
	if len(parts.Attachments) != 1 {
		t.Fatalf("Attachments = %+v, want one visible attachment", parts.Attachments)
	}
	att := parts.Attachments[0]
	if att.PartPath != "5" {
		t.Fatalf("attachment PartPath = %q, want 1-based index across all display parts", att.PartPath)
	}
	if att.Filename != "invite.ics" {
		t.Fatalf("attachment Filename = %q, want invite.ics", att.Filename)
	}
	if att.ContentType != "text/calendar" {
		t.Fatalf("attachment ContentType = %q, want text/calendar", att.ContentType)
	}
	if att.Size != int64(len("BEGIN:VCALENDAR\r\nEND:VCALENDAR")) {
		t.Fatalf("attachment Size = %d, want calendar body length", att.Size)
	}
}

func TestParseDisplayPartsReturnsErrorOnPartBodyReadError(t *testing.T) {
	raw := []byte("Content-Type: text/plain\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"!!!!\r\n")

	if _, err := parseDisplayParts(raw); err == nil {
		t.Fatal("parseDisplayParts() returned nil error for invalid transfer encoding body")
	}
}

func TestSendRecipientsDedupesAcrossVisibleAndBlindRecipients(t *testing.T) {
	opts := SendOptions{
		To:  []string{"Alice Example <Alice@example.com>", "bob@example.com"},
		Cc:  []string{"alice@example.com"},
		Bcc: []string{"BOB@example.com", "Carol Example <carol@example.com>"},
	}
	got, err := sendRecipients(opts)
	if err != nil {
		t.Fatalf("sendRecipients: %v", err)
	}
	want := []string{"Alice@example.com", "bob@example.com", "carol@example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("recipients = %v, want %v", got, want)
	}
}

func TestSendRecipientsRejectsAddressGroups(t *testing.T) {
	_, err := sendRecipients(SendOptions{To: []string{"Group: alice@example.com;"}})
	if err == nil {
		t.Fatal("sendRecipients accepted an address group as a mailbox")
	}
}

func TestApplyPostBuildHookSemantics(t *testing.T) {
	raw := []byte("Subject: hi\r\n\r\nbody")

	got, err := applyPostBuildHook(raw, nil)
	if err != nil {
		t.Fatalf("nil hook: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("nil hook changed raw: %q", got)
	}

	got, err = applyPostBuildHook(raw, func(in []byte) ([]byte, error) {
		if !bytes.Equal(in, raw) {
			t.Fatalf("hook input = %q, want %q", in, raw)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("nil transform: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("nil transform changed raw: %q", got)
	}

	signed := []byte("signed\r\n")
	got, err = applyPostBuildHook(raw, func([]byte) ([]byte, error) {
		return signed, nil
	})
	if err != nil {
		t.Fatalf("signed transform: %v", err)
	}
	if !bytes.Equal(got, signed) {
		t.Fatalf("signed transform = %q, want %q", got, signed)
	}

	sentinel := errors.New("sign failed")
	_, err = applyPostBuildHook(raw, func([]byte) ([]byte, error) {
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want wrapping %v", err, sentinel)
	}
}

func TestAppendCopyFallbackSearchUsesMessageID(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	raw := []byte("From: sender@example.test\r\nTo: user@example.test\r\nMessage-ID: <sent-copy@example.test>\r\nSubject: sent\r\n\r\nbody")

	origAppendCommand := newAppendCommand
	newAppendCommand = func(_ *imapclient.Client, folder string, _ int64, options *imap.AppendOptions) appendCommand {
		return &nilAppendUIDCommand{
			t:       t,
			user:    fixture.user,
			folder:  folder,
			options: options,
		}
	}
	t.Cleanup(func() { newAppendCommand = origAppendCommand })

	origAfterClose := afterAppendCommandClose
	afterAppendCommandClose = func() {
		fixture.appendMessageWithSubject("newer")
	}
	t.Cleanup(func() { afterAppendCommandClose = origAfterClose })

	uid, uidvalidity, err := fixture.client.appendCopy(context.Background(), fixture.mailbox, raw, []imap.Flag{imap.FlagSeen})
	if err != nil {
		t.Fatalf("appendCopy: %v", err)
	}
	if uid != 1 {
		t.Fatalf("appendCopy uid = %d, want Message-ID match uid 1 instead of newest uid", uid)
	}
	if uidvalidity == 0 {
		t.Fatal("appendCopy returned zero uidvalidity")
	}
}

func TestSearchUIDsNilCriteriaReturnsNewestFirstAndAllowsReadWriteReselect(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	first := fixture.appendMessageWithSubject("oldest")
	second := fixture.appendMessageWithSubject("middle")
	third := fixture.appendMessageWithSubject("newest")

	got, err := fixture.client.SearchUIDs(context.Background(), fixture.mailbox, nil)
	if err != nil {
		t.Fatalf("SearchUIDs(nil) = %v", err)
	}
	want := []uint32{third, second, first}
	if !slices.Equal(got, want) {
		t.Fatalf("SearchUIDs(nil) = %v, want %v", got, want)
	}

	fixture.client.mu.Lock()
	currentFolder := fixture.client.currentFolder
	currentReadOnly := fixture.client.currentReadOnly
	fixture.client.mu.Unlock()
	if currentFolder != fixture.mailbox || !currentReadOnly {
		t.Fatalf("selected folder=%q readOnly=%v, want %q read-only", currentFolder, currentReadOnly, fixture.mailbox)
	}

	if err := fixture.client.SetFlag(context.Background(), fixture.mailbox, second, string(imap.FlagSeen), true); err != nil {
		t.Fatalf("SetFlag after SearchUIDs = %v", err)
	}
	fixture.requireUnseen(2)
	fixture.client.mu.Lock()
	currentReadOnly = fixture.client.currentReadOnly
	fixture.client.mu.Unlock()
	if currentReadOnly {
		t.Fatal("SetFlag left mailbox selected read-only")
	}
}

func TestSearchUIDsAppliesCriteria(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	fixture.appendMessageWithSubject("invoice")
	wantUID := fixture.appendMessageWithSubject("receipt needle")
	fixture.appendMessageWithSubject("newsletter")

	got, err := fixture.client.SearchUIDs(context.Background(), fixture.mailbox, &imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "needle"}},
	})
	if err != nil {
		t.Fatalf("SearchUIDs(subject) = %v", err)
	}
	want := []uint32{wantUID}
	if !slices.Equal(got, want) {
		t.Fatalf("SearchUIDs(subject) = %v, want %v", got, want)
	}
}

func TestListMessagesFailedReconnectClearsSelection(t *testing.T) {
	f := newFetchMessageFixture(t)
	f.appendMessageWithSubject("first")
	if got, err := f.client.ListMessages(t.Context(), f.mailbox, ListMessagesOptions{}); err != nil || len(got) != 1 {
		t.Fatalf("initial listing = %d messages, %v", len(got), err)
	}
	if err := f.client.imap.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.client.ListMessages(ctx, f.mailbox, ListMessagesOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("reconnect error = %v, want cancellation", err)
	}
	if _, _, selected := f.client.CurrentFolder(); selected || f.client.currentMessages != 0 {
		t.Fatal("disconnected client retained the old selection")
	}
}

func TestListMessagesRefreshesRecreatedFolder(t *testing.T) {
	f := newFetchMessageFixture(t)
	const folder = "Work"
	opts := ListMessagesOptions{Limit: 1}
	if err := f.user.Create(folder, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.ListMessages(t.Context(), folder, opts); err != nil {
		t.Fatal(err)
	}
	name, oldValidity, ok := f.client.CurrentFolder()
	if !ok || name != folder || oldValidity == 0 {
		t.Fatal("empty folder did not publish its UIDVALIDITY")
	}

	// Another connection replaces the mailbox between two state checks.
	if err := f.user.Delete(folder); err != nil {
		t.Fatal(err)
	}
	if err := f.user.Create(folder, nil); err != nil {
		t.Fatal(err)
	}
	appendListFixtureMessageTo(t, f.user, folder)
	got, err := f.client.ListMessages(t.Context(), folder, opts)
	if err != nil {
		t.Fatal(err)
	}
	name, validity, ok := f.client.CurrentFolder()
	if !ok || name != folder || validity == 0 || validity == oldValidity {
		t.Fatalf("selection = (%q, %d, %t), want %q with a new UIDVALIDITY", name, validity, ok, folder)
	}
	if len(got) != 1 || got[0].Subject != "count" {
		t.Fatalf("expected the new folder's message, got %+v", got)
	}
}

func TestSearchUIDsIgnoresStaleZeroMailboxCount(t *testing.T) {
	fixture := newFetchMessageFixture(t)

	summaries, err := fixture.client.ListMessages(context.Background(), fixture.mailbox, ListMessagesOptions{})
	if err != nil {
		t.Fatalf("ListMessages(empty) = %v", err)
	}
	if len(summaries) != 0 {
		t.Fatalf("ListMessages(empty) returned %d messages, want 0", len(summaries))
	}

	// The decoder publishes Mailbox after waking the EXAMINE waiter.
	// Wait for its next response before inspecting the cached count.
	if err := fixture.client.imap.Noop().Wait(); err != nil {
		t.Fatalf("NOOP: %v", err)
	}
	fixture.client.mu.Lock()
	mb := fixture.client.imap.Mailbox()
	if mb == nil {
		fixture.client.mu.Unlock()
		t.Fatal("expected selected mailbox after ListMessages")
	}
	cachedMessages := mb.NumMessages
	fixture.client.mu.Unlock()
	if cachedMessages != 0 {
		t.Fatalf("cached mailbox messages = %d, want 0", cachedMessages)
	}

	wantUID := fixture.appendMessageWithSubject("late needle")
	fixture.client.mu.Lock()
	cachedMessages = fixture.client.imap.Mailbox().NumMessages
	fixture.client.mu.Unlock()
	if cachedMessages != 0 {
		t.Fatalf("cached mailbox messages after out-of-band append = %d, want stale 0", cachedMessages)
	}

	got, err := fixture.client.SearchUIDs(context.Background(), fixture.mailbox, &imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "needle"}},
	})
	if err != nil {
		t.Fatalf("SearchUIDs(subject) = %v", err)
	}
	want := []uint32{wantUID}
	if !slices.Equal(got, want) {
		t.Fatalf("SearchUIDs(subject) = %v, want %v", got, want)
	}
}

func TestCreateFolderIgnoresSubscribeFailure(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	serverDone := make(chan error, 1)
	go func() {
		defer serverConn.Close() //nolint:errcheck
		if _, err := serverConn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n")); err != nil {
			serverDone <- err
			return
		}
		reader := bufio.NewReader(serverConn)
		line, err := reader.ReadString('\n')
		if err != nil {
			serverDone <- err
			return
		}
		tag, _, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.Contains(line, "CREATE") || !strings.Contains(line, "Projects") {
			serverDone <- fmt.Errorf("first command = %q", line)
			return
		}
		if _, err := fmt.Fprintf(serverConn, "%s OK created\r\n", tag); err != nil {
			serverDone <- err
			return
		}
		line, err = reader.ReadString('\n')
		if err != nil {
			serverDone <- err
			return
		}
		tag, _, ok = strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.Contains(line, "SUBSCRIBE") || !strings.Contains(line, "Projects") {
			serverDone <- fmt.Errorf("second command = %q", line)
			return
		}
		if _, err := fmt.Fprintf(serverConn, "%s NO subscribe disabled\r\n", tag); err != nil {
			serverDone <- err
			return
		}
		serverDone <- nil
	}()

	client := &MailClient{imap: imapclient.New(clientConn, nil)}
	if err := client.CreateFolder(context.Background(), "Projects"); err != nil {
		t.Fatalf("CreateFolder returned subscribe failure: %v", err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestDeleteFolderLeavesSelectedMailboxBeforeDelete(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	if err := fixture.user.Create("Work", nil); err != nil {
		t.Fatalf("Create(Work) = %v", err)
	}
	if _, err := fixture.client.ListMessages(context.Background(), "Work", ListMessagesOptions{}); err != nil {
		t.Fatalf("ListMessages(Work) = %v", err)
	}

	if err := fixture.client.DeleteFolder(context.Background(), "Work"); err != nil {
		t.Fatalf("DeleteFolder(Work) = %v", err)
	}
	if _, err := fixture.user.Status("Work", &imap.StatusOptions{}); err == nil {
		t.Fatal("deleted mailbox still exists")
	}
	fixture.client.mu.Lock()
	currentFolder := fixture.client.currentFolder
	currentReadOnly := fixture.client.currentReadOnly
	fixture.client.mu.Unlock()
	if currentFolder != "INBOX" || !currentReadOnly {
		t.Fatalf("selected folder=%q readOnly=%v, want INBOX read-only", currentFolder, currentReadOnly)
	}
}

func TestFetchSummariesByUIDsPreservesCallerOrderAndDropsMissingUIDs(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	first := fixture.appendMessageWithSubject("first")
	second := fixture.appendMessageWithSubject("second")
	third := fixture.appendMessageWithSubject("third")

	got, err := fixture.client.FetchSummariesByUIDs(context.Background(), fixture.mailbox, []uint32{second, 0, 999999, third, second, first})
	if err != nil {
		t.Fatalf("FetchSummariesByUIDs() = %v", err)
	}
	gotUIDs := make([]uint32, 0, len(got))
	gotSubjects := make([]string, 0, len(got))
	for _, s := range got {
		gotUIDs = append(gotUIDs, s.UID)
		gotSubjects = append(gotSubjects, s.Subject)
	}
	wantUIDs := []uint32{second, third, second, first}
	if !slices.Equal(gotUIDs, wantUIDs) {
		t.Fatalf("uids = %v, want %v", gotUIDs, wantUIDs)
	}
	wantSubjects := []string{"second", "third", "second", "first"}
	if !slices.Equal(gotSubjects, wantSubjects) {
		t.Fatalf("subjects = %v, want %v", gotSubjects, wantSubjects)
	}
}

func TestIsUserVisibleAttachmentPart(t *testing.T) {
	tests := []struct {
		name              string
		contentType       string
		contentTypeParams map[string]string
		disposition       string
		dispositionParams map[string]string
		contentID         string
		want              bool
	}{
		{
			name:        "attachment disposition wins",
			contentType: "application/pdf",
			disposition: "attachment",
			want:        true,
		},
		{
			name:        "smime signature is metadata",
			contentType: "application/pkcs7-signature",
			disposition: "attachment",
			dispositionParams: map[string]string{
				"filename": "smime.p7s",
			},
			want: false,
		},
		{
			name:        "related cid part without disposition is inline render content",
			contentType: "image/png",
			contentTypeParams: map[string]string{
				"name": "logo.png",
			},
			contentID: "<logo@example.test>",
			want:      false,
		},
		{
			name:        "legacy name parameter is an attachment",
			contentType: "application/octet-stream",
			contentTypeParams: map[string]string{
				"name": "archive.bin",
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isUserVisibleAttachmentPart(tt.contentType, tt.contentTypeParams, tt.disposition, tt.dispositionParams, tt.contentID)
			if got != tt.want {
				t.Fatalf("isUserVisibleAttachmentPart() = %v, want %v", got, tt.want)
			}
		})
	}
}

func attachmentFilenames(in []Attachment) []string {
	out := make([]string, 0, len(in))
	for _, a := range in {
		out = append(out, a.Filename)
	}
	return out
}

func readMessageFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", "messages", name))
	if err != nil {
		t.Fatalf("read fixture %q: %v", name, err)
	}
	return raw
}

type fetchMessageFixture struct {
	t       *testing.T
	client  *MailClient
	user    *imapmemserver.User
	mailbox string
}

func newFetchMessageFixture(t *testing.T) *fetchMessageFixture {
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

	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return memServer.NewSession(), nil, nil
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
	imapClient := imapclient.New(conn, nil)
	if err := imapClient.Login(username, password).Wait(); err != nil {
		t.Fatalf("Login().Wait() = %v", err)
	}
	t.Cleanup(func() {
		_ = imapClient.Close()
	})

	return &fetchMessageFixture{
		t:       t,
		client:  &MailClient{imap: imapClient},
		user:    user,
		mailbox: mailbox,
	}
}

func (f *fetchMessageFixture) appendMessage(raw []byte, flags ...imap.Flag) uint32 {
	f.t.Helper()
	data, err := f.user.Append(f.mailbox, newSizedLiteral(raw), &imap.AppendOptions{Flags: flags})
	if err != nil {
		f.t.Fatalf("Append(%q) = %v", f.mailbox, err)
	}
	return uint32(data.UID)
}

func (f *fetchMessageFixture) appendMessageWithSubject(subject string, flags ...imap.Flag) uint32 {
	f.t.Helper()
	raw := []byte("From: sender@example.test\nTo: user@example.test\nSubject: " + subject + "\n\nbody\n")
	return f.appendMessage(raw, flags...)
}

func (f *fetchMessageFixture) requireUnseen(want uint32) {
	f.t.Helper()
	status, err := f.user.Status(f.mailbox, &imap.StatusOptions{NumUnseen: true})
	if err != nil {
		f.t.Fatalf("Status(%q) = %v", f.mailbox, err)
	}
	if status.NumUnseen == nil {
		f.t.Fatal("Status returned nil NumUnseen")
	}
	if *status.NumUnseen != want {
		f.t.Fatalf("unseen count: got %d, want %d", *status.NumUnseen, want)
	}
}

type nilAppendUIDCommand struct {
	t       *testing.T
	user    *imapmemserver.User
	folder  string
	options *imap.AppendOptions

	buf      bytes.Buffer
	closeErr error
	once     sync.Once
}

func (c *nilAppendUIDCommand) Write(p []byte) (int, error) {
	return c.buf.Write(p)
}

func (c *nilAppendUIDCommand) Close() error {
	c.once.Do(func() {
		_, c.closeErr = c.user.Append(c.folder, newSizedLiteral(c.buf.Bytes()), c.options)
	})
	return c.closeErr
}

func (c *nilAppendUIDCommand) Wait() (*imap.AppendData, error) {
	if err := c.Close(); err != nil {
		c.t.Helper()
		return nil, err
	}
	return nil, nil
}

type sizedLiteral struct {
	*bytes.Reader
	size int64
}

func newSizedLiteral(raw []byte) *sizedLiteral {
	return &sizedLiteral{
		Reader: bytes.NewReader(raw),
		size:   int64(len(raw)),
	}
}

func (s *sizedLiteral) Size() int64 {
	return s.size
}

// recordingConn tees everything the client writes so a test can assert on the
// exact IMAP commands sent over the wire.
type recordingConn struct {
	net.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *recordingConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.buf.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *recordingConn) sent() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *recordingConn) reset() {
	c.mu.Lock()
	c.buf.Reset()
	c.mu.Unlock()
}

const (
	listFixtureMailbox     = "INBOX"
	listFixtureSentMailbox = "Sent"
)

// newListFixture stands up an in-memory IMAP server advertising the given
// capabilities and returns a MailClient plus the recorder for the client's
// writes. The recorder is reset after login so only post-login commands show.
func newListFixture(t *testing.T, caps imap.CapSet) (*MailClient, *recordingConn, *imapmemserver.User) {
	t.Helper()
	const username, password = "user@example.test", "password"

	memServer := imapmemserver.New()
	user := imapmemserver.NewUser(username, password)
	if err := user.Create(listFixtureMailbox, nil); err != nil {
		t.Fatalf("Create(%q) = %v", listFixtureMailbox, err)
	}
	memServer.AddUser(user)

	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return memServer.NewSession(), nil, nil
		},
		InsecureAuth: true,
		Caps:         caps,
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

	rc := &recordingConn{Conn: ln.Dial()}
	client := imapclient.New(rc, nil)
	if err := client.Login(username, password).Wait(); err != nil {
		t.Fatalf("Login().Wait() = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	rc.reset()
	return &MailClient{imap: client}, rc, user
}

type specialUseOnlySession struct {
	*imapmemserver.UserSession
}

func (s *specialUseOnlySession) List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	attrs := []imap.MailboxAttr(nil)
	if options.ReturnSpecialUse {
		attrs = append(attrs, imap.MailboxAttrSent)
	}
	return w.WriteList(&imap.ListData{
		Attrs:   attrs,
		Delim:   '/',
		Mailbox: listFixtureSentMailbox,
	})
}

func newSpecialUseOnlyListFixture(t *testing.T) (*MailClient, *recordingConn, *imapmemserver.User) {
	t.Helper()
	const username, password = "user@example.test", "password"

	user := imapmemserver.NewUser(username, password)
	if err := user.Create(listFixtureSentMailbox, nil); err != nil {
		t.Fatalf("Create(%q) = %v", listFixtureSentMailbox, err)
	}

	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &specialUseOnlySession{UserSession: imapmemserver.NewUserSession(user)}, nil, nil
		},
		InsecureAuth: true,
		Caps: imap.CapSet{
			imap.CapIMAP4rev1:  {},
			imap.CapSpecialUse: {},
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

	rc := &recordingConn{Conn: ln.Dial()}
	client := imapclient.New(rc, nil)
	if err := client.Login(username, password).Wait(); err != nil {
		t.Fatalf("Login().Wait() = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	rc.reset()
	return &MailClient{imap: client}, rc, user
}

// ListFolders must gate the LIST-EXTENDED RETURN options on the server's
// advertised capabilities: a server that only speaks IMAP4rev1 (greenmail,
// older Dovecot) rejects an unexpected RETURN token, so the client must issue a
// plain LIST and fall back to per-folder STATUS.
func TestListFoldersGatesReturnOptionsOnServerCapabilities(t *testing.T) {
	t.Run("basic server gets a plain LIST", func(t *testing.T) {
		mc, rc, user := newListFixture(t, imap.CapSet{imap.CapIMAP4rev1: {}})
		appendListFixtureMessage(t, user)
		folders, err := mc.ListFolders(context.Background())
		if err != nil {
			t.Fatalf("ListFolders: %v", err)
		}
		sent := rc.sent()
		listLine := firstIMAPCommandLine(sent, "LIST")
		if listLine == "" {
			t.Fatalf("expected a LIST command, sent: %q", sent)
		}
		if strings.Contains(listLine, "RETURN") {
			t.Fatalf("server without LIST-EXTENDED must get a plain LIST, but client sent RETURN options: %q", listLine)
		}
		if firstIMAPCommandLine(sent, "STATUS") == "" {
			t.Fatalf("plain LIST must fall back to per-folder STATUS, sent: %q", sent)
		}
		inbox := folderByName(folders, listFixtureMailbox)
		if inbox == nil {
			t.Fatalf("expected INBOX, got %+v", folders)
		}
		if inbox.Messages != 1 || inbox.Unseen != 1 {
			t.Fatalf("fallback STATUS counts: got messages=%d unseen=%d, want 1/1", inbox.Messages, inbox.Unseen)
		}
		if inbox.UIDNext != 2 {
			t.Fatalf("fallback STATUS UIDNEXT = %d, want 2", inbox.UIDNext)
		}
	})

	t.Run("extended server gets RETURN options", func(t *testing.T) {
		mc, rc, user := newListFixture(t, imap.CapSet{
			imap.CapIMAP4rev1:    {},
			imap.CapListExtended: {},
			imap.CapListStatus:   {},
			imap.CapSpecialUse:   {},
		})
		appendListFixtureMessage(t, user)
		folders, err := mc.ListFolders(context.Background())
		if err != nil {
			t.Fatalf("ListFolders: %v", err)
		}
		listLine := firstIMAPCommandLine(rc.sent(), "LIST")
		if !strings.Contains(listLine, "RETURN") || !strings.Contains(listLine, "STATUS") {
			t.Fatalf("server advertising LIST-EXTENDED/LIST-STATUS should get RETURN STATUS, sent: %q", rc.sent())
		}
		if got := folderByName(folders, listFixtureMailbox); got == nil || got.Messages != 1 || got.Unseen != 1 || got.UIDNext != 2 {
			t.Fatalf("LIST-STATUS counts: got %+v, want INBOX messages=1 unseen=1 uidnext=2", got)
		}
	})

	t.Run("IMAP4rev2 server gets implied RETURN STATUS", func(t *testing.T) {
		mc, rc, user := newListFixture(t, imap.CapSet{
			imap.CapIMAP4rev2: {},
		})
		appendListFixtureMessage(t, user)
		folders, err := mc.ListFolders(context.Background())
		if err != nil {
			t.Fatalf("ListFolders: %v", err)
		}
		listLine := firstIMAPCommandLine(rc.sent(), "LIST")
		if !strings.Contains(listLine, "RETURN") || !strings.Contains(listLine, "STATUS") {
			t.Fatalf("IMAP4rev2 implies LIST-EXTENDED/LIST-STATUS and should get RETURN STATUS, sent: %q", rc.sent())
		}
		if got := folderByName(folders, listFixtureMailbox); got == nil || got.Messages != 1 || got.Unseen != 1 {
			t.Fatalf("IMAP4rev2 LIST-STATUS counts: got %+v, want INBOX messages=1 unseen=1", got)
		}
	})

	t.Run("SPECIAL-USE server gets RETURN SPECIAL-USE without LIST-EXTENDED", func(t *testing.T) {
		mc, rc, user := newSpecialUseOnlyListFixture(t)
		appendListFixtureMessageTo(t, user, listFixtureSentMailbox)
		folders, err := mc.ListFolders(context.Background())
		if err != nil {
			t.Fatalf("ListFolders: %v", err)
		}
		sent := rc.sent()
		listLine := firstIMAPCommandLine(sent, "LIST")
		if !strings.Contains(listLine, "RETURN") || !strings.Contains(listLine, "SPECIAL-USE") {
			t.Fatalf("server advertising SPECIAL-USE should get RETURN SPECIAL-USE, sent: %q", sent)
		}
		if strings.Contains(listLine, "STATUS") {
			t.Fatalf("server without LIST-STATUS must not get RETURN STATUS, sent: %q", listLine)
		}
		if firstIMAPCommandLine(sent, "STATUS") == "" {
			t.Fatalf("SPECIAL-USE-only server must fall back to STATUS counts, sent: %q", sent)
		}
		sentFolder := folderByName(folders, listFixtureSentMailbox)
		if sentFolder == nil {
			t.Fatalf("expected Sent, got %+v", folders)
		}
		if sentFolder.SpecialUse != "sent" || sentFolder.Messages != 1 || sentFolder.Unseen != 1 {
			t.Fatalf("SPECIAL-USE fallback folder: got %+v, want special_use=sent messages=1 unseen=1", sentFolder)
		}
	})
}

func appendListFixtureMessage(t *testing.T, user *imapmemserver.User) {
	t.Helper()
	appendListFixtureMessageTo(t, user, listFixtureMailbox)
}

func appendListFixtureMessageTo(t *testing.T, user *imapmemserver.User, mailbox string) {
	t.Helper()
	raw := []byte("From: sender@example.test\nTo: user@example.test\nSubject: count\n\nbody\n")
	if _, err := user.Append(mailbox, newSizedLiteral(raw), &imap.AppendOptions{}); err != nil {
		t.Fatalf("Append(%q) = %v", mailbox, err)
	}
}

func firstIMAPCommandLine(sent, command string) string {
	for _, line := range strings.Split(sent, "\r\n") {
		if strings.Contains(line, " "+command+" ") {
			return line
		}
	}
	return ""
}

func folderByName(folders []Folder, name string) *Folder {
	for i := range folders {
		if strings.EqualFold(folders[i].Name, name) {
			return &folders[i]
		}
	}
	return nil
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
