package http

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// TestMailclientPoolSessionIDsCoversEveryHeldSession lists sessions with
// a cached client, a remembered dial failure, or a dial in flight: the
// sweeper has to be able to release all three once the session is gone.
func TestMailclientPoolSessionIDsCoversEveryHeldSession(t *testing.T) {
	p := NewMailclientPool()
	cached, failed, dialing := uuid.New(), uuid.New(), uuid.New()
	p.Put(cached, &mailclient.MailClient{})
	if _, err := p.GetOrDial(context.Background(), failed, func(context.Context) (*mailclient.MailClient, error) {
		return nil, errors.New("imap down")
	}); err == nil {
		t.Fatal("expected the failing dial to error")
	}
	release := make(chan struct{})
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.GetOrDial(context.Background(), dialing, func(context.Context) (*mailclient.MailClient, error) {
			close(started)
			<-release
			return &mailclient.MailClient{}, nil
		})
	}()
	<-started
	defer func() {
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("in-flight dial did not finish")
		}
	}()

	got := map[uuid.UUID]bool{}
	for _, id := range p.SessionIDs() {
		got[id] = true
	}
	for name, id := range map[string]uuid.UUID{"cached": cached, "failed": failed, "dialing": dialing} {
		if !got[id] {
			t.Errorf("%s session missing from SessionIDs", name)
		}
	}
	if len(got) != 3 {
		t.Errorf("SessionIDs returned %d ids, want 3", len(got))
	}
}
