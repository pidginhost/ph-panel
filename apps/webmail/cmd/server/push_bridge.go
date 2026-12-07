// Bridge between the per-mailclient IDLE broker and the WebPush
// DeliveryHub. When a session logs in and a MailClient lands in the
// pool, the bridge starts one goroutine per active MailClient that
// drains the broker forever and forwards each event into the hub
// queue. The goroutine exits when the broker closes -- which the
// MailClient does on Close() during logout, pruning, or shutdown.
//
// Lifecycle: one goroutine per active mailclient. The bridge keeps a
// small in-process guard so duplicate Watch calls for the same
// MailClient do not double-subscribe the IDLE broker.

package main

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// pushBridge owns the long-running goroutines that translate
// mailclient.IdleEvent values into push.DeliveryHub fan-out calls.
type pushBridge struct {
	deliverMailboxChanged func(context.Context, uuid.UUID, string)
	mu                    sync.Mutex
	watched               map[*mailclient.MailClient]struct{}
}

// newPushBridge constructs the bridge. A nil hub is allowed -- Watch
// becomes a no-op so the rest of the server keeps booting even when
// the deployment has no VAPID config (see vapid.go's "warn and
// disable push" path).
func newPushBridge(hub *push.DeliveryHub) *pushBridge {
	b := &pushBridge{}
	if hub != nil {
		b.deliverMailboxChanged = hub.DeliverMailboxChanged
	}
	return b
}

// Watch starts a goroutine that subscribes to mc.Idle() and forwards
// every event to the hub under the given account scope. parent
// controls the goroutine's lifetime when the broker stays open longer
// than the parent context (graceful shutdown).
func (b *pushBridge) Watch(parent context.Context, mc *mailclient.MailClient, accountID uuid.UUID) {
	if b == nil || b.deliverMailboxChanged == nil || mc == nil || accountID == uuid.Nil {
		return
	}
	if parent == nil || parent.Err() != nil {
		return
	}
	broker := mc.Idle()
	if broker == nil {
		return
	}
	if !b.markWatching(mc) {
		return
	}
	events, unsubscribe := broker.Subscribe(16)
	go b.run(parent, events, func() {
		unsubscribe()
		b.unmarkWatching(mc)
	}, accountID)
}

func (b *pushBridge) markWatching(mc *mailclient.MailClient) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watched == nil {
		b.watched = map[*mailclient.MailClient]struct{}{}
	}
	if _, ok := b.watched[mc]; ok {
		return false
	}
	b.watched[mc] = struct{}{}
	return true
}

func (b *pushBridge) unmarkWatching(mc *mailclient.MailClient) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.watched, mc)
}

func (b *pushBridge) run(parent context.Context, events <-chan mailclient.IdleEvent, unsubscribe func(), accountID uuid.UUID) {
	if parent == nil {
		return
	}
	defer func() {
		if unsubscribe != nil {
			unsubscribe()
		}
	}()
	for {
		select {
		case <-parent.Done():
			return
		default:
		}
		select {
		case <-parent.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if parent.Err() != nil {
				return
			}
			mailboxID := methods.MailboxSlug(ev.Folder)
			if mailboxID == "" {
				continue
			}
			// Each delivery runs in its own goroutine so a slow push
			// service does not back up the IDLE stream. The hub
			// applies its own deadline (DefaultDeliveryTimeout) so
			// orphans do not pile up.
			go b.deliverMailboxChanged(parent, accountID, mailboxID)
		}
	}
}
