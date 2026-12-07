package control

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// memFakeWriter records memory writes and no-ops the rest of the
// AccountUsageWriter surface so applyTenantUsage can be exercised
// without a database. Every account is homed on node.
type memFakeWriter struct {
	node     uuid.UUID
	memUsed  map[uuid.UUID]int64
	memLimit map[uuid.UUID]int64
	runtime  int
}

func (f *memFakeWriter) AccountHome(_ context.Context, nodeID, _ uuid.UUID) (models.ResourceHome, error) {
	return models.HomeFor(nodeID, uuid.NullUUID{UUID: f.node, Valid: true}), nil
}
func (f *memFakeWriter) UpdateDiskUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return nil
}
func (f *memFakeWriter) UpdateBandwidthUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return nil
}
func (f *memFakeWriter) UpdateRedisUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return nil
}
func (f *memFakeWriter) UpdateRuntimeUsage(context.Context, uuid.UUID, uuid.UUID, float64, int, int) error {
	f.runtime++
	return nil
}
func (f *memFakeWriter) UpdateMemoryUsage(_ context.Context, _, id uuid.UUID, usedMB, limitMB int64) error {
	if f.memUsed == nil {
		f.memUsed = map[uuid.UUID]int64{}
		f.memLimit = map[uuid.UUID]int64{}
	}
	f.memUsed[id] = usedMB
	f.memLimit[id] = limitMB
	return nil
}

func newMemTestService(w AccountUsageWriter) *Service {
	return &Service{usage: w, logger: slog.Default()}
}

func TestApplyTenantUsage_WritesMemory(t *testing.T) {
	id := uuid.New()
	w := &memFakeWriter{node: uuid.New()}
	s := newMemTestService(w)

	if err := s.applyTenantUsage(context.Background(), w.node, map[string]string{
		"tenant_id":       id.String(),
		"memory_used_mb":  "256",
		"memory_limit_mb": "512",
	}); err != nil {
		t.Fatalf("apply tenant usage: %v", err)
	}

	if got := w.memUsed[id]; got != 256 {
		t.Errorf("memory_used_mb: want 256, got %d", got)
	}
	if got := w.memLimit[id]; got != 512 {
		t.Errorf("memory_limit_mb: want 512, got %d", got)
	}
	if w.runtime != 0 {
		t.Errorf("a memory-only event must not touch runtime usage; got %d calls", w.runtime)
	}
}

// TestApplyTenantUsage_MemoryZeroLimitStillWrites pins that an
// unlimited cgroup (memory_limit_mb=0) still records the used figure.
func TestApplyTenantUsage_MemoryZeroLimitStillWrites(t *testing.T) {
	id := uuid.New()
	w := &memFakeWriter{node: uuid.New()}
	s := newMemTestService(w)

	if err := s.applyTenantUsage(context.Background(), w.node, map[string]string{
		"tenant_id":       id.String(),
		"memory_used_mb":  "100",
		"memory_limit_mb": "0",
	}); err != nil {
		t.Fatalf("apply tenant usage: %v", err)
	}

	if _, ok := w.memUsed[id]; !ok {
		t.Fatal("memory usage was not written for an unlimited-ceiling tenant")
	}
	if got := w.memUsed[id]; got != 100 {
		t.Errorf("memory_used_mb: want 100, got %d", got)
	}
}

// TestApplyTenantUsage_NoMemoryFieldsNoWrite pins that an event
// without any memory field does not issue a memory write.
func TestApplyTenantUsage_NoMemoryFieldsNoWrite(t *testing.T) {
	id := uuid.New()
	w := &memFakeWriter{node: uuid.New()}
	s := newMemTestService(w)

	if err := s.applyTenantUsage(context.Background(), w.node, map[string]string{
		"tenant_id":    id.String(),
		"disk_used_mb": "10",
	}); err != nil {
		t.Fatalf("apply tenant usage: %v", err)
	}

	if _, ok := w.memUsed[id]; ok {
		t.Error("a non-memory event must not issue a memory write")
	}
}
