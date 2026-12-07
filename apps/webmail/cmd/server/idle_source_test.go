package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

func TestPoolIdleSourceTranslatesRawFolderToMailboxID(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	sessionID := uuid.New()
	mc := &mailclient.MailClient{}
	pool.Put(sessionID, mc)
	src := &poolIdleSource{pool: pool}

	ch, unsub, result := src.Subscribe(context.Background(), sessionID, methods.MailboxSlug("INBOX"))
	if result != push.IdleSubscribeReady {
		t.Fatalf("result = %v, want IdleSubscribeReady", result)
	}
	defer unsub()

	mc.Idle().Publish(mailclient.IdleEvent{
		Folder: "INBOX",
		Counts: mailclient.IdleCounts{Exists: 4},
	})

	select {
	case ev := <-ch:
		if ev.MailboxID != methods.MailboxSlug("INBOX") {
			t.Fatalf("MailboxID = %q, want %q", ev.MailboxID, methods.MailboxSlug("INBOX"))
		}
		if ev.Exists != 4 {
			t.Fatalf("Exists = %d, want 4", ev.Exists)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for translated idle event")
	}
}

func TestTranslateIdleDropsWhenOutputBufferFull(t *testing.T) {
	in := make(chan mailclient.IdleEvent, 2)
	out := make(chan push.IdleSourceEvent, 1)
	done := make(chan struct{})
	var dropped atomic.Uint64

	go translateIdle(in, out, done, &dropped)
	in <- mailclient.IdleEvent{Folder: "INBOX", Counts: mailclient.IdleCounts{Exists: 1}}
	in <- mailclient.IdleEvent{Folder: "Sent", Counts: mailclient.IdleCounts{Exists: 2}}
	close(in)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("translateIdle blocked on a full output channel")
	}
	if got := dropped.Load(); got != 1 {
		t.Fatalf("dropped events = %d, want 1", got)
	}
	select {
	case ev, ok := <-out:
		if !ok {
			t.Fatal("expected the first event before output closed")
		}
		if ev.MailboxID != methods.MailboxSlug("INBOX") {
			t.Fatalf("MailboxID = %q, want %q", ev.MailboxID, methods.MailboxSlug("INBOX"))
		}
	default:
		t.Fatal("expected one buffered output event")
	}
	if _, ok := <-out; ok {
		t.Fatal("output channel should close after input drains")
	}
}

func TestPoolIdleSourceReportsDroppedTranslationEvents(t *testing.T) {
	src := &poolIdleSource{}
	in := make(chan mailclient.IdleEvent, 2)
	out := make(chan push.IdleSourceEvent, 1)
	done := make(chan struct{})

	go translateIdle(in, out, done, &src.dropped)
	in <- mailclient.IdleEvent{Folder: "INBOX"}
	in <- mailclient.IdleEvent{Folder: "Sent"}
	close(in)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("translateIdle blocked on a full output channel")
	}
	if got := src.droppedEvents(); got != 1 {
		t.Fatalf("droppedEvents = %d, want 1", got)
	}
}

// TestPoolIdleSourceStartsWatcherForSubscribedMailbox is the wiring this
// phase exists for: an open SSE stream must put an IMAP IDLE watcher on the
// mailbox it streams, and take it away again when the stream ends.
func TestPoolIdleSourceStartsWatcherForSubscribedMailbox(t *testing.T) {
	pool := wmhttp.NewMailclientPool()
	sessionID := uuid.New()
	mc := &mailclient.MailClient{}
	pool.Put(sessionID, mc)

	dialer := newRecordingDialer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchers := newIdleWatcherManager(ctx, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
	defer watchers.Close()

	src := &poolIdleSource{
		pool:     pool,
		watchers: watchers,
		resolveFolder: func(*mailclient.MailClient, string) (string, bool) {
			return "INBOX", true
		},
	}

	_, unsubscribe, result := src.Subscribe(context.Background(), sessionID, methods.MailboxSlug("INBOX"))
	if result != push.IdleSubscribeReady {
		t.Fatalf("result = %v, want IdleSubscribeReady", result)
	}
	call := dialer.next(t, "the watcher dial")
	if call.folder != "INBOX" || call.sessionID != sessionID {
		t.Fatalf("dialed %q for %s, want INBOX for %s", call.folder, call.sessionID, sessionID)
	}

	unsubscribe()
	waitClosed(t, call.watcher, "the watcher to stop with the stream")
	waitEmpty(t, watchers)
}

// TestPoolIdleSourceDeclinesUnknownMailbox keeps an unresolved stream from
// suppressing WebPush as though it had a working watcher. EventStreamServer
// still opens a keepalive-only stream when Subscribe reports false.
func TestPoolIdleSourceDeclinesUnknownMailbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := wmhttp.NewMailclientPool()
		sessionID := uuid.New()
		pool.Put(sessionID, &mailclient.MailClient{})

		dialer := newRecordingDialer()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		watchers := newIdleWatcherManager(ctx, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		defer watchers.Close()

		src := &poolIdleSource{
			pool:     pool,
			watchers: watchers,
			resolveFolder: func(*mailclient.MailClient, string) (string, bool) {
				return "", false
			},
		}

		ch, unsubscribe, result := src.Subscribe(context.Background(), sessionID, "mbox-unknown")
		if result != push.IdleSubscribeUnavailable || ch != nil || unsubscribe != nil {
			t.Fatalf("unknown mailbox with no recovery wired must be keepalive-only, got %v", result)
		}

		dialer.expectNoDial(t)
	})
}

// TestPoolIdleSourceWarmsStrandedSession covers the window after a webmail
// restart. The mailclient pool is in-memory, so a still-valid session has no
// client until something re-dials it, and the stream that reconnects first
// finds nothing to watch. Rather than sit on keepalives until the SPA rotates
// its stream token, the source re-dials in the background and asks the client
// to come back.
func TestPoolIdleSourceWarmsStrandedSession(t *testing.T) {
	warmed := make(chan struct{}, 4)
	src := &poolIdleSource{
		pool: wmhttp.NewMailclientPool(),
		warm: func(context.Context) error {
			warmed <- struct{}{}
			return nil
		},
	}

	_, _, result := src.Subscribe(context.Background(), uuid.New(), methods.MailboxSlug("INBOX"))
	if result != push.IdleSubscribeRetry {
		t.Fatalf("result = %v, want IdleSubscribeRetry", result)
	}
	select {
	case <-warmed:
	case <-time.After(2 * time.Second):
		t.Fatal("stranded session was not warmed")
	}
}

// TestPoolIdleSourceWarmsOncePerCooldown keeps the retry hint from becoming a
// reconnect loop: a session that stays unservable after a warm -- a deleted
// mailbox, say -- must fall back to a keepalive-only stream.
func TestPoolIdleSourceWarmsOncePerCooldown(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "failure", err: errors.New("imap unavailable")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warms atomic.Int64
			started := make(chan struct{})
			src := &poolIdleSource{
				pool:   wmhttp.NewMailclientPool(),
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				warm: func(context.Context) error {
					warms.Add(1)
					close(started)
					return tt.err
				},
			}
			sessionID := uuid.New()

			if _, _, r := src.Subscribe(context.Background(), sessionID, "mbox-x"); r != push.IdleSubscribeRetry {
				t.Fatalf("first result = %v, want IdleSubscribeRetry", r)
			}
			<-started
			waitForIdleSourceResult(t, src, sessionID, "mbox-x", push.IdleSubscribeUnavailable)

			if _, _, r := src.Subscribe(context.Background(), sessionID, "mbox-x"); r != push.IdleSubscribeUnavailable {
				t.Fatalf("result after warm = %v, want IdleSubscribeUnavailable inside the cooldown", r)
			}
			if got := warms.Load(); got != 1 {
				t.Fatalf("warms = %d, want exactly 1 inside the cooldown", got)
			}
		})
	}
}

func waitForIdleSourceResult(t *testing.T, src *poolIdleSource, sessionID uuid.UUID, mailboxID string, want push.IdleSubscribeResult) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	for {
		_, _, result := src.Subscribe(context.Background(), sessionID, mailboxID)
		if result == want {
			return
		}
		if result != push.IdleSubscribeRetry {
			t.Fatalf("result while waiting = %v, want %v or IdleSubscribeRetry", result, want)
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for result %v", want)
		}
	}
}

// TestPoolIdleSourceWithoutWarmStaysUnavailable pins the behaviour when no
// recovery is wired: keepalive-only, never a retry the server cannot honour.
func TestPoolIdleSourceWithoutWarmStaysUnavailable(t *testing.T) {
	src := &poolIdleSource{pool: wmhttp.NewMailclientPool()}

	if _, _, r := src.Subscribe(context.Background(), uuid.New(), "mbox-x"); r != push.IdleSubscribeUnavailable {
		t.Fatalf("result = %v, want IdleSubscribeUnavailable", r)
	}
}

// TestPoolIdleSourceWarmsWhenMailboxUnresolved covers the second half of the
// restart window: the client is back but its folder slug map is empty until
// something lists mailboxes, so the mailbox id cannot be turned into a folder.
func TestPoolIdleSourceWarmsWhenMailboxUnresolved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := wmhttp.NewMailclientPool()
		sessionID := uuid.New()
		pool.Put(sessionID, &mailclient.MailClient{})
		warmed := make(chan struct{}, 1)

		dialer := newRecordingDialer()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		watchers := newIdleWatcherManager(ctx, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		defer watchers.Close()

		src := &poolIdleSource{
			pool:     pool,
			watchers: watchers,
			resolveFolder: func(*mailclient.MailClient, string) (string, bool) {
				return "", false
			},
			warm: func(context.Context) error {
				warmed <- struct{}{}
				return nil
			},
		}

		if _, _, r := src.Subscribe(context.Background(), sessionID, "mbox-x"); r != push.IdleSubscribeRetry {
			t.Fatalf("result = %v, want IdleSubscribeRetry", r)
		}
		select {
		case <-warmed:
		case <-time.After(2 * time.Second):
			t.Fatal("unresolved mailbox did not trigger a warm")
		}
		dialer.expectNoDial(t)
	})
}
