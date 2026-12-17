package repo_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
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

var registerPlanRepoScanDriver sync.Once

func TestPlanRepoReadsNullableDescription(t *testing.T) {
	registerPlanRepoScanDriver.Do(func() {
		sql.Register("plan_repo_scan_test", planRepoScanDriver{})
	})
	db, err := sql.Open("plan_repo_scan_test", "")
	if err != nil {
		t.Fatalf("open scan test db: %v", err)
	}
	defer db.Close() //nolint:errcheck

	r := repo.NewPlanRepo(db)
	ctx := t.Context()

	got, err := r.FindByID(ctx, uuid.New())
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	assertNullablePlanDescription(t, "FindByID", got.Description)

	list, total, err := r.List(ctx, 10, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if total != 1 {
		t.Fatalf("List total = %d, want 1", total)
	}
	if len(list) != 1 {
		t.Fatalf("List len = %d, want 1", len(list))
	}
	assertNullablePlanDescription(t, "List", list[0].Description)

	creatorList, total, err := r.ListByCreator(ctx, uuid.New(), 10, 0)
	if err != nil {
		t.Fatalf("ListByCreator: %v", err)
	}
	if total != 1 {
		t.Fatalf("ListByCreator total = %d, want 1", total)
	}
	if len(creatorList) != 1 {
		t.Fatalf("ListByCreator len = %d, want 1", len(creatorList))
	}
	assertNullablePlanDescription(t, "ListByCreator", creatorList[0].Description)
}

func assertNullablePlanDescription(t *testing.T, label, description string) {
	t.Helper()
	if description != "" {
		t.Fatalf("%s description = %q, want empty string for NULL", label, description)
	}
}

type planRepoScanDriver struct{}

func (planRepoScanDriver) Open(string) (driver.Conn, error) {
	return planRepoScanConn{}, nil
}

type planRepoScanConn struct{}

func (planRepoScanConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not implemented")
}

func (planRepoScanConn) Close() error {
	return nil
}

func (planRepoScanConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not implemented")
}

func (planRepoScanConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "COUNT(*)") {
		return &planRepoScanRows{
			columns: []string{"count"},
			values:  []driver.Value{int64(1)},
		}, nil
	}
	return &planRepoScanRows{
		columns: planRepoScanColumns(),
		values:  planRepoScanValues(),
	}, nil
}

type planRepoScanRows struct {
	columns []string
	values  []driver.Value
	sent    bool
}

func (r *planRepoScanRows) Columns() []string {
	return r.columns
}

func (r *planRepoScanRows) Close() error {
	return nil
}

func (r *planRepoScanRows) Next(dest []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	r.sent = true
	copy(dest, r.values)
	return nil
}

func planRepoScanColumns() []string {
	return []string{
		"id", "name", "description", "kind",
		"disk_space_mb", "bandwidth_mb", "memory_mb", "cpu_cores",
		"max_domains", "max_subdomains", "max_parked_domains",
		"max_email_accounts", "max_email_forwarders", "max_email_lists", "email_quota_mb",
		"outbound_mail_per_hour", "redis_max_memory_mb",
		"max_databases", "max_database_users",
		"apps_enabled", "is_default",
		"cpu_limit", "pmem_mb", "vmem_mb",
		"max_entry_procs", "nproc", "io_limit", "iops_limit",
		"inodes_soft", "inodes_hard", "mysql_cpu_limit", "mysql_io_limit",
		"dedicated_ip", "created_by",
		"created_at", "updated_at",
	}
}

func planRepoScanValues() []driver.Value {
	now := time.Unix(1_700_000_000, 0).UTC()
	return []driver.Value{
		"00000000-0000-0000-0000-000000000001", "Nullable Description Plan", nil, models.KindHosting,
		int64(1024), int64(2048), int64(512), int64(1),
		int64(3), int64(4), int64(5),
		int64(6), int64(7), int64(8), int64(9),
		int64(10), int64(0),
		int64(11), int64(12),
		"{file-manager,db-manager}", false,
		int64(800), int64(1024), int64(0),
		int64(20), int64(30), int64(40), int64(50),
		int64(60), int64(70), int64(80), int64(90),
		false, nil,
		now, now,
	}
}

func TestPlanRepoRedisMaxMemoryMB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close() //nolint:errcheck

	r := repo.NewPlanRepo(db)
	ctx := context.Background()

	plan := &models.Plan{
		Name:             "redis-quota-test-" + uuid.New().String(),
		DiskSpaceMB:      1024,
		BandwidthMB:      2048,
		RedisMaxMemoryMB: 256,
	}
	if err := r.Create(ctx, plan); err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() {
		if err := r.Delete(ctx, plan.ID); err != nil {
			t.Logf("cleanup Delete: %v", err)
		}
	}()

	got, err := r.FindByID(ctx, plan.ID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	if got == nil {
		t.Fatal("plan not found after create")
	}
	if got.RedisMaxMemoryMB != 256 {
		t.Fatalf("RedisMaxMemoryMB = %d, want 256", got.RedisMaxMemoryMB)
	}

	got.RedisMaxMemoryMB = 512
	if err := r.Update(ctx, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	updated, err := r.FindByID(ctx, plan.ID)
	if err != nil {
		t.Fatalf("FindByID after update: %v", err)
	}
	if updated.RedisMaxMemoryMB != 512 {
		t.Fatalf("after Update RedisMaxMemoryMB = %d, want 512", updated.RedisMaxMemoryMB)
	}
}
