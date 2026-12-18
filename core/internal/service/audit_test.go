package service

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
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

// openAuditStore returns a store that lets every write through.
func openAuditStore() *blockingAuditStore {
	store := &blockingAuditStore{gate: make(chan struct{})}
	close(store.gate)
	return store
}

// The audit log keeps the client's address, not the port of one connection.
func TestAuditLoggerStoresTheClientAddress(t *testing.T) {
	for _, tc := range []struct{ name, remoteAddr, want string }{
		{"IPv4", "203.0.113.5:51234", "203.0.113.5"},
		{"IPv4 without port", "203.0.113.5", "203.0.113.5"},
		{"IPv6", "[2001:db8::42]:51234", "2001:db8::42"},
		{"IPv6 without port", "2001:db8::42", "2001:db8::42"},
		{"longest IPv6", "[2001:db8:1234:5678:9abc:def1:2345:6789]:51234", "2001:db8:1234:5678:9abc:def1:2345:6789"},
		{"IPv4 in IPv6", "[::ffff:203.0.113.5]:51234", "203.0.113.5"},
		{"IPv6 with zone", "[fe80::1234:5678:9abc:def1%a-long-interface-name]:51234", "fe80::1234:5678:9abc:def1"},
		{"unix socket", "@", ""},
		{"not an address", strings.Repeat("x", 100), ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openAuditStore()
			audit := newAuditLoggerWithStore(store)
			req := httptest.NewRequest("POST", "/plans", nil)
			req.RemoteAddr = tc.remoteAddr
			audit.Log(req, models.AuditCreate, "plan", "plan-1", nil)
			audit.Flush()
			if store.count() != 1 {
				t.Fatalf("audit writes persisted = %d, want 1", store.count())
			}
			if got := store.created[0].IPAddress; got != tc.want {
				t.Fatalf("stored address = %q, want %q", got, tc.want)
			}
		})
	}
}

// A full IPv6 address with its port is longer than audit_logs.ip_address,
// and PostgreSQL then refuses the whole entry.
func TestAuditLoggerKeepsEntriesOfFullIPv6Clients(t *testing.T) {
	// Only the integration job runs migrations before starting the packages.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	resource := uuid.NewString()
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM audit_logs WHERE resource_id=$1`, resource); err != nil {
			t.Errorf("clean up: %v", err)
		}
	})
	entry := newAuditEntry(t, "[2001:db8:1234:5678:9abc:def1:2345:6789]:51234", resource)
	if err := repo.NewAuditLogRepo(db).Create(context.Background(), entry); err != nil {
		t.Fatalf("store the entry: %v", err)
	}
	var stored string
	if err := db.QueryRow(`SELECT ip_address FROM audit_logs WHERE resource_id=$1`, resource).Scan(&stored); err != nil {
		t.Fatalf("read the entry: %v", err)
	}
	if want := "2001:db8:1234:5678:9abc:def1:2345:6789"; stored != want {
		t.Fatalf("stored address = %q, want %q", stored, want)
	}
}

// newAuditEntry is the entry the logger writes for a request from
// remoteAddr, without a user: audit_logs.user_id must name a stored one.
func newAuditEntry(t *testing.T, remoteAddr, resource string) *models.AuditLog {
	t.Helper()
	store := openAuditStore()
	audit := newAuditLoggerWithStore(store)
	req := httptest.NewRequest("POST", "/plans", nil)
	req.RemoteAddr = remoteAddr
	audit.Log(req, models.AuditCreate, "plan", resource, nil)
	audit.Flush()
	if store.count() != 1 {
		t.Fatalf("audit writes = %d, want 1", store.count())
	}
	entry := store.created[0]
	entry.UserID = nil
	return entry
}
