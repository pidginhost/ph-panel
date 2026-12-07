package service

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// blockingAuditStore blocks every Create until released, recording
// completed writes. Lets the test hold an audit write in flight the
// way a slow database would.
type blockingAuditStore struct {
	mu      sync.Mutex
	gate    chan struct{}
	created []*models.AuditLog
}

func (s *blockingAuditStore) Create(_ context.Context, entry *models.AuditLog) error {
	<-s.gate
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, entry)
	return nil
}

func (s *blockingAuditStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.created)
}

// TestAuditLoggerFlushWaitsForPendingWrites pins the synchronization
// contract: Flush returns only after every audit write issued before
// it has been persisted. Without it, process shutdown (and any test)
// can lose in-flight audit entries — the write is a fire-and-forget
// goroutine.
func TestAuditLoggerFlushWaitsForPendingWrites(t *testing.T) {
	store := &blockingAuditStore{gate: make(chan struct{})}
	audit := newAuditLoggerWithStore(store)

	req := httptest.NewRequest("POST", "/plans", nil)
	audit.Log(req, models.AuditCreate, "plan", "plan-1", nil)

	flushed := make(chan struct{})
	go func() {
		audit.Flush()
		close(flushed)
	}()

	select {
	case <-flushed:
		t.Fatal("Flush returned while a write was still in flight")
	case <-time.After(50 * time.Millisecond):
	}

	close(store.gate)

	select {
	case <-flushed:
	case <-time.After(2 * time.Second):
		t.Fatal("Flush did not return after the write completed")
	}

	if got := store.count(); got != 1 {
		t.Fatalf("audit writes persisted = %d, want 1", got)
	}
}
