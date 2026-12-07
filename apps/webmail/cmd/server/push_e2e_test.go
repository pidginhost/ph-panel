// End-to-end push delivery test for Phase 3.
//
// Drives a single IDLE event through the full production wiring and
// checks that a httptest-backed push service receives one
// aes128gcm-encoded POST per registered subscription, with the
// expected Authorization + Content-Encoding framing. The test stitches
// together the same pieces main() builds: a Sender backed by real
// VAPID keys, a DeliveryHub, the push bridge, and a MailClient whose
// IDLE broker we drive directly.

package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// fakeStore minimally satisfies push.LiveSubscriber + push.FailureRecorder.
type fakeStore struct {
	subs []pushsub.Record
	seen atomic.Int32
	flag atomic.Int32
}

func (f *fakeStore) ListLive(_ context.Context, _ uuid.UUID) ([]pushsub.Record, error) {
	return f.subs, nil
}
func (f *fakeStore) TouchSeen(_ context.Context, _ pushsub.Record, _ time.Time) error {
	f.seen.Add(1)
	return nil
}
func (f *fakeStore) MarkFailed(_ context.Context, _ pushsub.Record, _ time.Time) error {
	f.flag.Add(1)
	return nil
}

func generateSubscription(t *testing.T, accountID uuid.UUID, endpoint string) pushsub.Record {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ecdh keygen: %v", err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatalf("auth: %v", err)
	}
	return pushsub.Record{
		ID:             uuid.New(),
		EmailAccountID: accountID,
		Endpoint:       endpoint,
		P256DH:         priv.PublicKey().Bytes(),
		Auth:           auth,
		KeyID:          "e2e-key",
	}
}

func TestPushE2E_IdleEventDeliversToSubscriptions(t *testing.T) {
	hits := make(chan *http.Request, 4)
	client := pushE2ETestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Drain the body so the response.Body cleanup in the sender
		// path sees a complete connection.
		_ = r.Body.Close()
		hits <- r
		w.WriteHeader(http.StatusCreated)
	}))

	accountID := uuid.New()
	store := &fakeStore{subs: []pushsub.Record{
		generateSubscription(t, accountID, "http://push-e2e.test/push/a"),
		generateSubscription(t, accountID, "http://push-e2e.test/push/b"),
	}}

	privKey, pubKey, err := push.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("vapid keys: %v", err)
	}
	sender, err := push.NewSender(push.SenderConfig{
		VAPID: push.VAPIDConfig{
			PrivateKey: privKey,
			PublicKey:  pubKey,
			Subject:    "mailto:webmaster@example.com",
			KeyID:      "e2e-key",
		},
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("new sender: %v", err)
	}

	hub, err := push.NewDeliveryHub(push.DeliveryHubConfig{
		Store:    store,
		Recorder: store,
		Sender:   sender,
		Logger:   slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}

	bridge := newPushBridge(hub)
	mc := &mailclient.MailClient{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge.Watch(ctx, mc, accountID)

	mc.Idle().Publish(mailclient.IdleEvent{
		Folder: "INBOX",
		Counts: mailclient.IdleCounts{Exists: 11},
	})

	// Two subscriptions => two pushes.
	for i := 0; i < 2; i++ {
		select {
		case req := <-hits:
			if got := req.Header.Get("Content-Encoding"); got != "aes128gcm" {
				t.Fatalf("Content-Encoding=%q, want aes128gcm", got)
			}
			if got := req.Header.Get("Content-Type"); got != "application/octet-stream" {
				t.Fatalf("Content-Type=%q, want application/octet-stream", got)
			}
			if got := req.Header.Get("Authorization"); !strings.HasPrefix(got, "vapid ") {
				t.Fatalf("Authorization=%q, want vapid prefix", got)
			}
			if got := req.Header.Get("TTL"); got == "" {
				t.Fatal("missing TTL header")
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("push %d did not arrive within deadline", i+1)
		}
	}

	// Both subscriptions get TouchSeen on 201; nothing should be
	// flagged failed. We allow a small grace period for the bridge
	// goroutine to complete its post-Send hop.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if store.seen.Load() == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := store.seen.Load(); got != 2 {
		t.Fatalf("TouchSeen calls: got %d, want 2", got)
	}
	if got := store.flag.Load(); got != 0 {
		t.Fatalf("MarkFailed calls: got %d, want 0", got)
	}
}

func TestPushE2E_GoneSubscriptionFlagsFailed(t *testing.T) {
	client := pushE2ETestClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))

	accountID := uuid.New()
	store := &fakeStore{subs: []pushsub.Record{
		generateSubscription(t, accountID, "http://push-e2e.test/push/dead"),
	}}

	privKey, pubKey, err := push.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	sender, err := push.NewSender(push.SenderConfig{
		VAPID: push.VAPIDConfig{
			PrivateKey: privKey,
			PublicKey:  pubKey,
			Subject:    "mailto:webmaster@example.com",
			KeyID:      "e2e-key",
		},
		HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	hub, err := push.NewDeliveryHub(push.DeliveryHubConfig{
		Store:    store,
		Recorder: store,
		Sender:   sender,
		Logger:   slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := newPushBridge(hub)
	mc := &mailclient.MailClient{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge.Watch(ctx, mc, accountID)

	mc.Idle().Publish(mailclient.IdleEvent{Folder: "INBOX"})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if store.flag.Load() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := store.flag.Load(); got != 1 {
		t.Fatalf("MarkFailed calls: got %d, want 1", got)
	}
	if got := store.seen.Load(); got != 0 {
		t.Fatalf("TouchSeen calls: got %d, want 0", got)
	}
}

type pushE2ERoundTripFunc func(*http.Request) (*http.Response, error)

func (f pushE2ERoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func pushE2ETestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: pushE2ERoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}
