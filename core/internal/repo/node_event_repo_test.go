package repo_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestNodeEventRepo_InsertAndList(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	now := time.Now().UTC().Truncate(time.Second)
	e := &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      "0000000000000001",
		EventType:    "cert_renewed",
		Severity:     models.EventSeverityInfo,
		ResourceType: "domain",
		ResourceID:   "example.com",
		Message:      "cert renewed for [example.com]",
		Metadata:     json.RawMessage(`{"bundle_id":"b1"}`),
		OccurredAt:   now,
	}
	inserted, err := r.Insert(ctx, e)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if !inserted {
		t.Error("first insert of a fresh event_id should return ok=true")
	}

	got, err := r.ListByNode(ctx, nodeID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 event, got %d", len(got))
	}
	if got[0].EventType != "cert_renewed" {
		t.Errorf("event_type: want cert_renewed, got %q", got[0].EventType)
	}
	if got[0].Message != e.Message {
		t.Errorf("message: want %q, got %q", e.Message, got[0].Message)
	}
	// Compare JSONB semantically: Postgres normalises JSONB on the way
	// out (whitespace after colons, key ordering), so a byte-for-byte
	// compare against the input would spuriously fail.
	if !jsonSemanticEqual(t, e.Metadata, got[0].Metadata) {
		t.Errorf("metadata round-trip failed: want %s, got %s", e.Metadata, got[0].Metadata)
	}
}

// jsonSemanticEqual reports whether two JSON documents are equal ignoring
// insignificant formatting differences such as whitespace and key order.
func jsonSemanticEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		t.Fatalf("unmarshal want metadata %q: %v", a, err)
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		t.Fatalf("unmarshal got metadata %q: %v", b, err)
	}
	return reflect.DeepEqual(av, bv)
}

func TestNodeEventRepo_DuplicateEventIDIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	e := &models.NodeEvent{
		NodeID: nodeID, EventID: "dedup-1", EventType: "cert_renewed",
		Severity: models.EventSeverityInfo, OccurredAt: time.Now(),
	}
	first, err := r.Insert(ctx, e)
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if !first {
		t.Fatal("first insert should be ok=true")
	}

	// A retry of the same batch hits the unique index: no row inserted,
	// no error. The caller treats this as "panel already has it".
	second, err := r.Insert(ctx, e)
	if err != nil {
		t.Fatalf("second insert must not fail: %v", err)
	}
	if second {
		t.Error("duplicate (node_id, event_id) should return ok=false")
	}

	// Only one row exists.
	got, err := r.ListByNode(ctx, nodeID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("dedup broken: got %d rows, expected 1", len(got))
	}
}

func TestNodeEventRepo_SameEventIDDifferentNodesCoexist(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeA, cleanupA := createTestNode(t, db)
	defer cleanupA()
	nodeB, cleanupB := createTestNode(t, db)
	defer cleanupB()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	// Agent outbox sequences reset per agent, so "event_id 00...01"
	// is common across nodes and must NOT collide.
	for _, nid := range []uuid.UUID{nodeA, nodeB} {
		ok, err := r.Insert(ctx, &models.NodeEvent{
			NodeID: nid, EventID: "0000000000000001", EventType: "cert_renewed",
			Severity: models.EventSeverityInfo, OccurredAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("insert for %s: %v", nid, err)
		}
		if !ok {
			t.Errorf("insert for %s should be a fresh insert", nid)
		}
	}
}

func TestNodeEventRepo_ListByNodeOrderNewestFirst(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	// Insert three events with explicit occurred_at values. received_at
	// will order by insert sequence (NOW() monotonic per-tx).
	for i := 0; i < 3; i++ {
		_, err := r.Insert(ctx, &models.NodeEvent{
			NodeID:     nodeID,
			EventID:    "seq-" + string(rune('a'+i)),
			EventType:  "drift_fixed",
			Severity:   models.EventSeverityInfo,
			OccurredAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
		time.Sleep(5 * time.Millisecond) // ensure distinct received_at ordering
	}

	got, err := r.ListByNode(ctx, nodeID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 events, got %d", len(got))
	}
	for i := 0; i < len(got)-1; i++ {
		if got[i].ReceivedAt.Before(got[i+1].ReceivedAt) {
			t.Errorf("entry %d (%v) older than entry %d (%v); should be newest-first",
				i, got[i].ReceivedAt, i+1, got[i+1].ReceivedAt)
		}
	}
}

func TestNodeEventRepo_ListByNodeRespectsLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	for i := 0; i < 5; i++ {
		_, err := r.Insert(ctx, &models.NodeEvent{
			NodeID:     nodeID,
			EventID:    "lim-" + string(rune('a'+i)),
			EventType:  "drift_fixed",
			Severity:   models.EventSeverityInfo,
			OccurredAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	got, err := r.ListByNode(ctx, nodeID, 3)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("limit=3 should return 3 rows, got %d", len(got))
	}
}

func TestNodeEventRepo_InsertRejectsMissingFields(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	cases := []struct {
		name string
		ev   *models.NodeEvent
	}{
		{"nil event", nil},
		{"missing node_id", &models.NodeEvent{EventID: "x", EventType: "y"}},
		{"missing event_id", &models.NodeEvent{NodeID: nodeID, EventType: "y"}},
		{"missing event_type", &models.NodeEvent{NodeID: nodeID, EventID: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := r.Insert(t.Context(), tc.ev); err == nil {
				t.Fatal("expected validation error, got nil")
			}
		})
	}
}

func TestNodeEventRepo_CountByType(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()

	before := time.Now().Add(-1 * time.Second)
	for i := 0; i < 4; i++ {
		_, err := r.Insert(ctx, &models.NodeEvent{
			NodeID: nodeID, EventID: "c-" + string(rune('a'+i)),
			EventType:  "cert_renewal_failed",
			Severity:   models.EventSeverityWarn,
			OccurredAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	// One event of a different type — must not be counted.
	_, err := r.Insert(ctx, &models.NodeEvent{
		NodeID: nodeID, EventID: "other-1", EventType: "cert_renewed",
		Severity: models.EventSeverityInfo, OccurredAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("insert other: %v", err)
	}

	n, err := r.CountByType(ctx, nodeID, "cert_renewal_failed", before)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 4 {
		t.Errorf("count of failed renewals: want 4, got %d", n)
	}
}

func TestNodeEventRepo_HasUnresolvedOrphanDetectedByResource(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()
	tenantID := uuid.NewString()

	has, err := r.HasUnresolvedOrphanDetected(ctx, nodeID, tenantID, "domain", "ghost.example")
	if err != nil {
		t.Fatalf("pre-check: %v", err)
	}
	if has {
		t.Fatal("missing orphan_detected row must not authorize resolution actions")
	}

	_, err = r.Insert(ctx, &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      "scan:orphan_detected:" + tenantID + ":domain:ghost.example",
		EventType:    "orphan_detected",
		Severity:     models.EventSeverityWarn,
		ResourceType: "domain",
		ResourceID:   "ghost.example",
		Metadata:     json.RawMessage(fmt.Sprintf(`{"tenant_id":%q}`, tenantID)),
		OccurredAt:   time.Now(),
	})
	if err != nil {
		t.Fatalf("insert orphan: %v", err)
	}

	has, err = r.HasUnresolvedOrphanDetected(ctx, nodeID, tenantID, "domain", "ghost.example")
	if err != nil {
		t.Fatalf("lookup inserted orphan: %v", err)
	}
	if !has {
		t.Fatal("unresolved orphan_detected row should authorize the matching action")
	}

	has, err = r.HasUnresolvedOrphanDetected(ctx, nodeID, uuid.NewString(), "domain", "ghost.example")
	if err != nil {
		t.Fatalf("lookup wrong tenant: %v", err)
	}
	if has {
		t.Fatal("tenant_id metadata must be part of the orphan match")
	}

	if err := r.ResolveByResource(ctx, nodeID, "domain", "ghost.example"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	has, err = r.HasUnresolvedOrphanDetected(ctx, nodeID, tenantID, "domain", "ghost.example")
	if err != nil {
		t.Fatalf("lookup resolved orphan: %v", err)
	}
	if has {
		t.Fatal("resolved orphan_detected row must not authorize another action")
	}
}

func scanDriftEvent(nodeID uuid.UUID, eventType, tenantID, resourceID string, occurred time.Time) *models.NodeEvent {
	return &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      "scan:" + eventType + ":" + tenantID + ":subdomain:" + resourceID,
		EventType:    eventType,
		Severity:     models.EventSeverityWarn,
		ResourceType: "subdomain",
		ResourceID:   resourceID,
		Message:      "drift",
		Metadata:     json.RawMessage(fmt.Sprintf(`{"tenant_id":%q}`, tenantID)),
		OccurredAt:   occurred,
	}
}

func driftRow(t *testing.T, r *repo.NodeEventRepo, nodeID uuid.UUID, eventID string) models.NodeEvent {
	t.Helper()
	all, _, err := r.ListFiltered(t.Context(), repo.EventFilter{NodeID: nodeID, Limit: 100})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	for _, e := range all {
		if e.EventID == eventID {
			return e
		}
	}
	t.Fatalf("event %s not found", eventID)
	return models.NodeEvent{}
}

func TestNodeEventRepo_RecordScanEventKeepsOpenRowFirstSeen(t *testing.T) {
	// The orphan_unresolved alert ages drift from occurred_at. Re-seeing
	// drift that is still open must not restart that clock, or persistent
	// drift would never alert.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	firstSeen := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	ev := scanDriftEvent(nodeID, "orphan_detected", "t1", "blog.example.com", firstSeen)
	if err := r.RecordScanEvent(t.Context(), ev); err != nil {
		t.Fatalf("first record: %v", err)
	}
	if err := r.RecordScanEvent(t.Context(), scanDriftEvent(nodeID, "orphan_detected", "t1", "blog.example.com", time.Now())); err != nil {
		t.Fatalf("second record: %v", err)
	}

	got := driftRow(t, r, nodeID, ev.EventID)
	if !got.OccurredAt.Equal(firstSeen) {
		t.Errorf("open drift occurred_at moved: want %s, got %s", firstSeen, got.OccurredAt)
	}
	if got.ResolvedAt != nil {
		t.Errorf("open drift must stay unresolved")
	}
}

func TestNodeEventRepo_RecordScanEventReopensResolvedRow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ev := scanDriftEvent(nodeID, "orphan_detected", "t1", "blog.example.com", time.Now().Add(-48*time.Hour))
	if err := r.RecordScanEvent(t.Context(), ev); err != nil {
		t.Fatalf("first record: %v", err)
	}
	if err := r.ResolveByResource(t.Context(), nodeID, "subdomain", "blog.example.com"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	seenAgain := time.Now().UTC().Truncate(time.Second)
	if err := r.RecordScanEvent(t.Context(), scanDriftEvent(nodeID, "orphan_detected", "t1", "blog.example.com", seenAgain)); err != nil {
		t.Fatalf("second record: %v", err)
	}

	got := driftRow(t, r, nodeID, ev.EventID)
	if got.ResolvedAt != nil {
		t.Fatalf("returning drift must reopen the resolved row")
	}
	if !got.OccurredAt.Equal(seenAgain) {
		t.Errorf("reopened drift must restart occurred_at: want %s, got %s", seenAgain, got.OccurredAt)
	}
}

func TestNodeEventRepo_ResolveDriftExceptScope(t *testing.T) {
	// Only this node's open orphan_detected / resource_missing rows that
	// are not in the keep-set may be resolved.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	otherNode, otherCleanup := createTestNode(t, db)
	defer otherCleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := t.Context()
	now := time.Now()
	kept := scanDriftEvent(nodeID, "orphan_detected", "t1", "live.example.com", now)
	stale := scanDriftEvent(nodeID, "orphan_detected", "t1", "stale.example.com", now)
	staleMissing := scanDriftEvent(nodeID, "resource_missing", "t1", "live.example.com", now)
	otherTenant := scanDriftEvent(nodeID, "orphan_detected", "t2", "live.example.com", now)
	otherNodeRow := scanDriftEvent(otherNode, "orphan_detected", "t1", "stale.example.com", now)
	for _, ev := range []*models.NodeEvent{kept, stale, staleMissing, otherTenant, otherNodeRow} {
		if err := r.RecordScanEvent(ctx, ev); err != nil {
			t.Fatalf("record %s: %v", ev.EventID, err)
		}
	}
	notDrift := &models.NodeEvent{
		NodeID: nodeID, EventID: "cert-1", EventType: "cert_renewal_failed",
		Severity: models.EventSeverityError, ResourceType: "subdomain", ResourceID: "stale.example.com",
		OccurredAt: now,
	}
	if _, err := r.Insert(ctx, notDrift); err != nil {
		t.Fatalf("insert cert event: %v", err)
	}

	startedAt, err := r.ScanStartedAt(ctx)
	if err != nil {
		t.Fatalf("read scan cutoff: %v", err)
	}
	resolved, err := r.ResolveDriftExcept(ctx, nodeID, []repo.DriftKey{
		{EventType: "orphan_detected", TenantID: "t1", ResourceType: "subdomain", ResourceID: "live.example.com"},
	}, startedAt)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved != 3 {
		t.Errorf("resolved count: want 3 (stale, staleMissing, otherTenant), got %d", resolved)
	}

	for _, c := range []struct {
		node     uuid.UUID
		eventID  string
		resolved bool
	}{
		{nodeID, kept.EventID, false},
		{nodeID, stale.EventID, true},
		{nodeID, staleMissing.EventID, true},
		{nodeID, otherTenant.EventID, true},
		{nodeID, notDrift.EventID, false},
		{otherNode, otherNodeRow.EventID, false},
	} {
		got := driftRow(t, r, c.node, c.eventID)
		if (got.ResolvedAt != nil) != c.resolved {
			t.Errorf("%s: resolved=%v, want %v", c.eventID, got.ResolvedAt != nil, c.resolved)
		}
	}
}
