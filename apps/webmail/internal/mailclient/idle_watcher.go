package mailclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// IdleWatcher owns a dedicated IMAP connection that watches a mailbox through
// IDLE or STATUS polling and republishes changes into an IdleBroker.
//
// It is the publisher the live-refresh pipeline was missing. Every other
// piece already existed -- the broker, the SSE event stream, the SPA's
// EventSource hook -- but nothing ever called IdleBroker.Publish, so a
// delivery produced no event and the inbox only updated on a manual reload.
//
// The connection is deliberately NOT the pooled one the RPC path uses. IDLE
// monopolises a connection: while it runs no other command can be sent, and
// the RPC path continuously changes the selected mailbox. Sharing one
// connection would mean tearing IDLE down around every request and would
// reintroduce exactly the selected-folder races the per-session RPC gate
// exists to prevent. A second connection keeps the two concerns apart.
//
// On the IDLE path, go-imap restarts the command itself every 28 minutes, so
// the RFC 2177 re-issue is handled by the library rather than here.
type IdleWatcher struct {
	client *imapclient.Client

	// stopPoll and pollDone exist only on the STATUS-poll fallback path,
	// taken when the server does not advertise IDLE. Both nil under IDLE.
	stopPoll chan struct{}
	pollDone chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// DefaultIdlePollInterval is the STATUS cadence used when the server does not
// advertise IDLE. Live refresh has to land inside a few seconds to be worth
// having, and STATUS on one mailbox is a cheap round trip.
const DefaultIdlePollInterval = 3 * time.Second

// IdleWatcherConfig configures a watcher. Dial and Login are injected so the
// watcher can be driven against an in-memory IMAP server in tests; production
// callers use DialIdleWatcher.
type IdleWatcherConfig struct {
	// Folder is the mailbox to watch, in IMAP form (e.g. "INBOX").
	Folder string
	// Broker receives an IdleEvent per mailbox change.
	Broker *IdleBroker
	// Dial returns a new, unauthenticated client built with the options the
	// watcher supplies. go-imap has no setter for the unilateral-data
	// handler, so it has to be installed at construction; that is why the
	// watcher hands the options down instead of taking a ready-made client.
	Dial func(*imapclient.Options) (*imapclient.Client, error)
	// Login authenticates the freshly dialled client.
	Login func(*imapclient.Client) error
	// PollInterval is the STATUS cadence of the no-IDLE fallback. A
	// non-positive value uses DefaultIdlePollInterval. It is ignored when the
	// server has IDLE.
	PollInterval time.Duration
}

// StartIdleWatcher dials, authenticates, EXAMINEs the folder and starts IDLE or
// STATUS polling. The returned watcher runs until Close or connection loss.
func StartIdleWatcher(cfg IdleWatcherConfig) (*IdleWatcher, error) {
	return startIdleWatcher(context.Background(), cfg)
}

func startIdleWatcher(ctx context.Context, cfg IdleWatcherConfig) (*IdleWatcher, error) {
	if cfg.Folder == "" {
		return nil, errors.New("mailclient: idle watcher needs a folder")
	}
	if cfg.Broker == nil {
		return nil, errors.New("mailclient: idle watcher needs a broker")
	}
	if cfg.Dial == nil || cfg.Login == nil {
		return nil, errors.New("mailclient: idle watcher needs Dial and Login")
	}
	folder := cfg.Folder
	broker := cfg.Broker
	dial := cfg.Dial
	login := cfg.Login
	pollInterval := cfg.PollInterval

	// The handler is installed at construction because unilateral data can
	// arrive as soon as the mailbox is selected. go-imap runs it inline and
	// blocks the client for its duration, which is safe here only because
	// IdleBroker.Publish never blocks: a full subscriber buffer drops the
	// event and counts it.
	opts := &imapclient.Options{
		UnilateralDataHandler: &imapclient.UnilateralDataHandler{
			Mailbox: func(data *imapclient.UnilateralDataMailbox) {
				if data == nil || data.NumMessages == nil {
					// Flag-only update (e.g. PERMANENTFLAGS). Nothing
					// the SPA needs to refetch a message list for.
					return
				}
				broker.Publish(IdleEvent{
					Folder: folder,
					Counts: IdleCounts{Exists: *data.NumMessages},
				})
			},
			Expunge: func(uint32) {
				// A removal changes the list too. Exists is left unset:
				// the EXPUNGE response carries a sequence number, not a
				// count, and the consumer refetches rather than trusting
				// the delta.
				broker.Publish(IdleEvent{Folder: folder})
			},
		},
	}

	client, err := dial(opts)
	if err != nil {
		return nil, fmt.Errorf("mailclient: idle dial: %w", err)
	}

	if err := login(client); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("mailclient: idle login: %w", err)
	}
	// Read-only: watching must never mark anything \Seen.
	_, err = runIdleStartupCommand(ctx, client, func() (*imap.SelectData, error) {
		return client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	})
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("mailclient: idle select %q: %w", folder, err)
	}
	caps, err := runIdleStartupCommand(ctx, client, func() (imap.CapSet, error) {
		return client.Caps(), nil
	})
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("mailclient: idle capabilities: %w", err)
	}
	if idlePollFallback(caps) {
		baseline, err := runIdleStartupCommand(ctx, client, func() (IdleCounts, error) {
			return pollStatus(client, folder)
		})
		if err != nil {
			_ = client.Close()
			return nil, fmt.Errorf("mailclient: idle status %q: %w", folder, err)
		}
		return startPollWatcher(client, IdleWatcherConfig{
			Folder:       folder,
			Broker:       broker,
			PollInterval: pollInterval,
		}, baseline), nil
	}
	_, err = runIdleStartupCommand(ctx, client, client.Idle)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("mailclient: idle: %w", err)
	}

	return &IdleWatcher{client: client}, nil
}

// runIdleStartupCommand bounds commands needed before the watcher can be
// supervised. Closing the connection is the only cancellation mechanism in
// go-imap's command API; reaping the goroutine also keeps command arguments
// from escaping their caller-owned lifetime.
func runIdleStartupCommand[T any](ctx context.Context, client *imapclient.Client, run func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	done := make(chan struct {
		value T
		err   error
	}, 1)
	go func() {
		value, err := run()
		done <- struct {
			value T
			err   error
		}{value: value, err: err}
	}()
	select {
	case result := <-done:
		return result.value, result.err
	case <-ctx.Done():
		select {
		case result := <-done:
			return result.value, result.err
		default:
		}
		_ = client.Close()
		<-done
		return zero, ctx.Err()
	}
}

// Done reports a channel closed when the watcher's connection is gone, either
// because the server or the network dropped it or because Close ran. The
// supervisor that owns the watcher selects on it to know when to reconnect: a
// watcher whose connection died stops publishing silently otherwise, which
// puts the SPA back on reload-only updates.
func (w *IdleWatcher) Done() <-chan struct{} {
	return w.client.Closed()
}

// Close stops IDLE and drops the connection. Safe to call more than once, and
// safe on a watcher whose connection already died.
func (w *IdleWatcher) Close() error {
	if w == nil {
		return nil
	}
	w.closeOnce.Do(func() {
		if w.stopPoll != nil {
			close(w.stopPoll)
		}
		// Neither STATUS nor a graceful IDLE/LOGOUT sequence has
		// command-level cancellation. The watcher connection is disposable,
		// so close its socket before waiting for any worker to exit.
		if w.client != nil {
			if err := w.client.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				w.closeErr = err
			}
		}
		if w.pollDone != nil {
			<-w.pollDone
		}
	})
	return w.closeErr
}

// idlePollFallback reports whether the watcher has to poll STATUS because the
// server offers no IDLE. IMAP4rev2 implies IDLE without advertising it, which
// CapSet.Has already accounts for.
func idlePollFallback(caps imap.CapSet) bool {
	return !caps.Has(imap.CapIdle)
}

// startPollWatcher is the fallback for a server without IDLE: poll STATUS on
// the folder and publish whenever the counts move. The dedicated connection is
// already open and authenticated, so this costs one small round trip per tick
// and never touches the pooled RPC connection.
func startPollWatcher(client *imapclient.Client, cfg IdleWatcherConfig, baseline IdleCounts) *IdleWatcher {
	interval := cfg.PollInterval
	if interval <= 0 {
		interval = DefaultIdlePollInterval
	}
	w := &IdleWatcher{
		client:   client,
		stopPoll: make(chan struct{}),
		pollDone: make(chan struct{}),
	}
	go w.poll(cfg.Folder, cfg.Broker, interval, baseline)
	return w
}

func (w *IdleWatcher) poll(folder string, broker *IdleBroker, interval time.Duration, last IdleCounts) {
	defer close(w.pollDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.stopPoll:
			return
		case <-w.client.Closed():
			return
		case <-ticker.C:
		}
		counts, err := pollStatus(w.client, folder)
		if err != nil {
			// The connection is the poller's only instrument. Drop it so
			// Done fires and the supervisor dials a replacement rather than
			// leaving a watcher that reports nothing.
			_ = w.client.Close()
			return
		}
		if counts == last {
			continue
		}
		last = counts
		broker.Publish(IdleEvent{Folder: folder, Counts: counts})
	}
}

func pollStatus(client *imapclient.Client, folder string) (IdleCounts, error) {
	data, err := client.Status(folder, &imap.StatusOptions{
		NumMessages: true,
		NumUnseen:   true,
		UIDNext:     true,
	}).Wait()
	if err != nil {
		return IdleCounts{}, err
	}
	return statusCounts(data), nil
}

func statusCounts(data *imap.StatusData) IdleCounts {
	if data == nil {
		return IdleCounts{}
	}
	counts := IdleCounts{UIDNext: uint32(data.UIDNext)}
	if data.NumMessages != nil {
		counts.Exists = *data.NumMessages
	}
	if data.NumUnseen != nil {
		counts.Unseen = *data.NumUnseen
	}
	return counts
}

// DialIdleWatcher is the production constructor: it dials IMAPS with the
// session's own TLS settings and root CA, authenticates with the credential
// cfg reveals, and starts watching folder.
//
// ctx bounds the complete startup through EXAMINE and the initial IDLE
// acknowledgement or STATUS baseline. The returned watcher outlives it and
// runs until Close; cancelling ctx afterwards does not stop it.
func DialIdleWatcher(ctx context.Context, cfg Config, folder string, broker *IdleBroker) (*IdleWatcher, error) {
	if cfg.Username == "" || (cfg.Password == "" && cfg.PasswordSource == nil) {
		return nil, errors.New("mailclient: idle watcher needs username and password")
	}
	pool, err := loadRootCAs(cfg.RootCAFile)
	if err != nil {
		return nil, err
	}
	cfg.rootCAs = pool
	addr := serverAddress(cfg.IMAPHost, cfg.IMAPPort)

	return startIdleWatcher(ctx, IdleWatcherConfig{
		Folder: folder,
		Broker: broker,
		Dial: func(opts *imapclient.Options) (*imapclient.Client, error) {
			dialer := &tls.Dialer{Config: cfg.imapTLS()}
			conn, dialErr := dialer.DialContext(ctx, "tcp", addr)
			if dialErr != nil {
				return nil, fmt.Errorf("imap dial %s: %w", addr, dialErr)
			}
			return imapclient.New(conn, opts), nil
		},
		Login: func(c *imapclient.Client) error {
			return cfg.withPassword(ctx, func(password string) error {
				return loginWithContext(ctx, c, cfg.Username, password)
			})
		},
	})
}
