// Adapter wiring the SSE EventStreamServer to the existing
// MailclientPool. When the SSE handler asks for the IDLE channel of a
// stream, look the MailClient up in the pool, re-publish its broker
// events into a push-shaped channel, and put an IMAP IDLE watcher on
// the streamed mailbox for as long as the stream lasts. The watcher
// publishes into the pooled client's own broker, so the WebPush
// bridge subscribed to it sees the same events.

package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	mailadapter "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/adapter"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// poolIdleSource adapts MailclientPool + mailclient.IdleBroker to
// the push.IdleSource interface the SSE handler consumes.
type poolIdleSource struct {
	pool *wmhttp.MailclientPool
	// watchers starts and stops the IMAP IDLE publishers. Nil leaves the
	// stream subscribed to a broker nothing publishes into.
	watchers *idleWatcherManager
	// resolveFolder maps the stream's mailbox slug to an IMAP folder name.
	// Injected so watcher lifecycle tests can control resolution.
	resolveFolder func(*mailclient.MailClient, string) (string, bool)
	// warm re-dials the session's mail client and repopulates its folder slug
	// map. The pool is in-memory, so after a webmail restart a still-valid
	// session has no client until an RPC rebuilds one, and the SSE stream that
	// reconnects first has nothing to watch. Production wires the same
	// Mailbox/list path the SPA would have taken. Nil disables recovery.
	warm    func(context.Context) error
	warmup  sessionWarmup
	logger  *slog.Logger
	dropped atomic.Uint64
}

const (
	// idleWarmCooldown bounds recovery attempts per session. One warm settles
	// the restart case; a session that stays unservable afterwards (a deleted
	// mailbox, say) must fall back to a keepalive-only stream instead of
	// bouncing the client every couple of seconds.
	idleWarmCooldown = 30 * time.Second
	idleWarmTimeout  = 20 * time.Second
)

// sessionWarmup rate-limits background recovery per session.
type sessionWarmup struct {
	mu       sync.Mutex
	inflight map[uuid.UUID]struct{}
	nextWarm map[uuid.UUID]time.Time
}

// begin reports whether the caller should start a warm, and whether the client
// should be asked to reconnect. A warm already running means someone else will
// fix this shortly, so the client is still told to come back.
func (w *sessionWarmup) begin(sessionID uuid.UUID, now time.Time) (start bool, retry bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.inflight == nil {
		w.inflight = map[uuid.UUID]struct{}{}
		w.nextWarm = map[uuid.UUID]time.Time{}
	}
	if _, running := w.inflight[sessionID]; running {
		return false, true
	}
	for id, at := range w.nextWarm {
		if now.After(at) {
			delete(w.nextWarm, id)
		}
	}
	if at, ok := w.nextWarm[sessionID]; ok && now.Before(at) {
		return false, false
	}
	w.inflight[sessionID] = struct{}{}
	return true, true
}

// finish clears the in-flight marker and opens the cooldown. The cooldown
// applies on success too: a warm that worked but left the stream unservable
// must not be repeated on every reconnect.
func (w *sessionWarmup) finish(sessionID uuid.UUID, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.inflight, sessionID)
	if w.nextWarm == nil {
		w.nextWarm = map[uuid.UUID]time.Time{}
	}
	w.nextWarm[sessionID] = now.Add(idleWarmCooldown)
}

// Subscribe resolves the session to its MailClient, starts a watcher on the
// streamed mailbox, and returns a channel re-publishing the broker's events in
// push shape. An unavailable result leaves the SSE stream in keepalive-only
// mode; a retry result tells it to reconnect after background recovery.
func (p *poolIdleSource) Subscribe(ctx context.Context, sessionID uuid.UUID, mailboxID string) (<-chan push.IdleSourceEvent, func(), push.IdleSubscribeResult) {
	mc, ok := p.pool.Lookup(sessionID)
	if !ok || mc == nil {
		return nil, nil, p.requestWarm(ctx, sessionID, "session has no mail client")
	}
	var folder string
	if p.watchers != nil {
		resolve := p.resolveFolder
		if resolve == nil {
			resolve = mailadapter.ResolveMailboxName
		}
		if folder, ok = resolve(mc, mailboxID); !ok {
			return nil, nil, p.requestWarm(ctx, sessionID, "mailbox is not in the session folder map")
		}
	}
	broker := mc.Idle()
	raw, brokerUnsub := broker.Subscribe(8)
	out := make(chan push.IdleSourceEvent, 8)
	done := make(chan struct{})
	go translateIdle(raw, out, done, &p.dropped)
	releaseWatcher := func() {}
	if p.watchers != nil {
		releaseWatcher = p.watchers.Acquire(sessionID, folder, broker)
	}
	unsubscribe := func() {
		releaseWatcher()
		brokerUnsub()
		// brokerUnsub closes raw, which exits translateIdle which
		// closes out and signals done. Wait for done so a caller
		// that immediately resubscribes does not race with the
		// goroutine still draining the old channel.
		<-done
	}
	return out, unsubscribe, push.IdleSubscribeReady
}

// requestWarm kicks off a background re-dial for a stream that cannot be served
// yet and reports what to tell the client. The warm runs on a detached context
// so it outlives this request; it keeps the request's values, which is how the
// mail client resolves the session.
func (p *poolIdleSource) requestWarm(ctx context.Context, sessionID uuid.UUID, reason string) push.IdleSubscribeResult {
	if p.warm == nil {
		p.log().Warn("webmail: no idle watcher for stream", "session_id", sessionID, "reason", reason)
		return push.IdleSubscribeUnavailable
	}
	start, retry := p.warmup.begin(sessionID, time.Now())
	if !retry {
		p.log().Warn("webmail: no idle watcher for stream",
			"session_id", sessionID, "reason", reason, "warm", "cooling down")
		return push.IdleSubscribeUnavailable
	}
	if start {
		p.log().Info("webmail: recovering mail client for event stream",
			"session_id", sessionID, "reason", reason)
		warmCtx := context.WithoutCancel(ctx)
		go func() {
			runCtx, cancel := context.WithTimeout(warmCtx, idleWarmTimeout)
			defer cancel()
			err := p.warm(runCtx)
			p.warmup.finish(sessionID, time.Now())
			if err != nil {
				p.log().Warn("webmail: event stream mail client recovery failed",
					"session_id", sessionID, "error", err)
			}
		}()
	}
	return push.IdleSubscribeRetry
}

func (p *poolIdleSource) log() *slog.Logger {
	if p.logger != nil {
		return p.logger
	}
	return slog.Default()
}

func (p *poolIdleSource) droppedEvents() uint64 {
	return p.dropped.Load()
}

func translateIdle(in <-chan mailclient.IdleEvent, out chan<- push.IdleSourceEvent, done chan<- struct{}, dropped *atomic.Uint64) {
	defer close(done)
	defer close(out)
	for ev := range in {
		next := push.IdleSourceEvent{
			MailboxID: methods.MailboxSlug(ev.Folder),
			Exists:    ev.Counts.Exists,
		}
		select {
		case out <- next:
		default:
			if dropped != nil {
				dropped.Add(1)
			}
		}
	}
}
