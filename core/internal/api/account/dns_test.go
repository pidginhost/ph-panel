package account

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestCreateDNSRecordSerialBumpFailureStillReturnsCreated(t *testing.T) {
	state := &dnsSerialFailureState{
		accountID: uuid.New(),
		domainID:  uuid.New(),
		zoneID:    uuid.New(),
		recordID:  uuid.New(),

		fleetNameserver: "ns1.example.net",
	}
	db := openDNSSerialFailureDB(t, state)
	defer db.Close() //nolint:errcheck

	audit := service.NewAuditLogger(db)
	handler := &Handler{
		domains:     repo.NewDomainRepo(db),
		dnsZones:    repo.NewDnsZoneRepo(db),
		dnsRecords:  repo.NewDnsRecordRepo(db),
		zoneCreator: service.NewZoneCreator(db),
		audit:       audit,
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
	})

	req := httptest.NewRequest(
		http.MethodPost,
		"/domains/"+state.domainID.String()+"/dns/records",
		strings.NewReader(`{"type":"A","name":"www","content":"192.0.2.10","ttl":300}`),
	)
	req = withDNSRequestContext(req, state.accountID, state.domainID)
	rec := httptest.NewRecorder()

	handler.CreateDNSRecord(rec, req)
	audit.Flush()

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 despite serial bump failure, got %d: %s", rec.Code, rec.Body.String())
	}
	if !state.zoneCreated() {
		t.Fatal("expected the missing zone to be created")
	}
	if calls := state.nsAutoSeedCallCount(); calls != 1 {
		t.Fatalf("expected the fleet nameserver seeded as apex NS once, got %d", calls)
	}
	if !state.recordCreated() {
		t.Fatal("expected dns record insert before serial bump failure")
	}
	if calls := state.incrementCallCount(); calls != 1 {
		t.Fatalf("expected one serial bump attempt, got %d", calls)
	}
	if !strings.Contains(logs.String(), "dns zone serial bump failed") {
		t.Fatalf("expected serial bump failure to be logged, got logs: %s", logs.String())
	}
}

// The zone and its apex NS records are written in one transaction, so a
// failed NS insert fails the request instead of leaving a zone that
// publishes no nameservers. The rollback itself is covered against
// PostgreSQL in the service package.
func TestGetDNSZoneNSSeedFailureFailsRequest(t *testing.T) {
	state := &dnsSerialFailureState{
		accountID:       uuid.New(),
		domainID:        uuid.New(),
		zoneID:          uuid.New(),
		fleetNameserver: "ns1.example.net",
		failNSAutoSeed:  true,
	}
	db := openDNSSerialFailureDB(t, state)
	defer db.Close() //nolint:errcheck

	audit := service.NewAuditLogger(db)
	handler := &Handler{
		domains:     repo.NewDomainRepo(db),
		dnsZones:    repo.NewDnsZoneRepo(db),
		dnsRecords:  repo.NewDnsRecordRepo(db),
		zoneCreator: service.NewZoneCreator(db),
		audit:       audit,
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
	})

	req := httptest.NewRequest(
		http.MethodGet,
		"/domains/"+state.domainID.String()+"/dns",
		nil,
	)
	req = withDNSRequestContext(req, state.accountID, state.domainID)
	rec := httptest.NewRecorder()

	handler.GetDNSZone(rec, req)
	audit.Flush()

	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "zone_get_failed") {
		t.Fatalf("expected 500 zone_get_failed when the NS insert fails, got %d: %s", rec.Code, rec.Body.String())
	}
	if calls := state.nsAutoSeedCallCount(); calls != 1 {
		t.Fatalf("expected one NS insert attempt, got %d", calls)
	}
	if !strings.Contains(logs.String(), "dns zone get or create failed") {
		t.Fatalf("expected the failure to be logged, got logs: %s", logs.String())
	}
}

func withDNSRequestContext(r *http.Request, accountID, domainID uuid.UUID) *http.Request {
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("domainID", domainID.String())

	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, routeCtx)
	ctx = context.WithValue(ctx, mw.CtxAccountID, accountID)
	ctx = context.WithValue(ctx, mw.CtxUserID, uuid.New())
	ctx = context.WithValue(ctx, mw.CtxRole, models.RoleAccount)
	return r.WithContext(ctx)
}

type dnsSerialFailureState struct {
	mu sync.Mutex

	accountID uuid.UUID
	domainID  uuid.UUID
	zoneID    uuid.UUID
	recordID  uuid.UUID

	// fleetNameserver, when set, is the one configured fleet nameserver.
	fleetNameserver string
	failNSAutoSeed  bool

	zoneWasCreated       bool
	recordWasCreated     bool
	incrementCalls       int
	nsAutoSeedCreateCall int
}

func (s *dnsSerialFailureState) zoneCreated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.zoneWasCreated
}

func (s *dnsSerialFailureState) recordCreated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordWasCreated
}

func (s *dnsSerialFailureState) incrementCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.incrementCalls
}

func (s *dnsSerialFailureState) nsAutoSeedCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nsAutoSeedCreateCall
}

var (
	dnsSerialFailureDriverOnce sync.Once
	dnsSerialFailureStates     sync.Map
)

func openDNSSerialFailureDB(t *testing.T, state *dnsSerialFailureState) *sql.DB {
	t.Helper()

	dnsSerialFailureDriverOnce.Do(func() {
		sql.Register("dns_serial_failure", dnsSerialFailureDriver{})
	})

	dsn := uuid.NewString()
	dnsSerialFailureStates.Store(dsn, state)
	t.Cleanup(func() {
		dnsSerialFailureStates.Delete(dsn)
	})

	db, err := sql.Open("dns_serial_failure", dsn)
	if err != nil {
		t.Fatalf("open fake sql driver: %v", err)
	}
	return db
}

type dnsSerialFailureDriver struct{}

func (dnsSerialFailureDriver) Open(name string) (driver.Conn, error) {
	state, ok := dnsSerialFailureStates.Load(name)
	if !ok {
		return nil, errors.New("unknown dns serial failure test database")
	}
	return &dnsSerialFailureConn{state: state.(*dnsSerialFailureState)}, nil
}

type dnsSerialFailureConn struct {
	state *dnsSerialFailureState
}

func (c *dnsSerialFailureConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepared statements are not supported")
}

func (c *dnsSerialFailureConn) Close() error {
	return nil
}

func (c *dnsSerialFailureConn) Begin() (driver.Tx, error) {
	return dnsSerialFailureTx{}, nil
}

type dnsSerialFailureTx struct{}

func (dnsSerialFailureTx) Commit() error   { return nil }
func (dnsSerialFailureTx) Rollback() error { return nil }

func (c *dnsSerialFailureConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "FROM domains WHERE id=$1"):
		return oneRow(
			[]string{
				"id", "account_id", "name", "type", "document_root", "status",
				"mail_routing", "ssl_enabled", "ssl_expires_at", "ssl_issuer",
				"ssl_fingerprint", "ssl_mode", "mta_sts_mode", "directory_index_mode",
				"php_version", "waf_mode", "caa_enabled", "alias_target_domain_id",
				"ownership_verified_at", "ownership_verified_via", "ownership_token", "created_at", "updated_at",
			},
			[]driver.Value{
				c.state.domainID.String(),
				c.state.accountID.String(),
				"example.test",
				models.DomainTypeMain,
				"public_html",
				models.DomainStatusActive,
				models.DomainMailRoutingLocal,
				false,
				nil,
				"",
				"",
				"acme",
				models.MTASTSModeNone,
				"default",
				"",
				"",
				true,
				nil,
				time.Now().UTC(),
				models.OwnershipViaLegacy,
				"0123456789abcdef0123456789abcdef",
				time.Now().UTC(),
				time.Now().UTC(),
			},
		), nil
	case strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM accounts WHERE id=$1 AND kind='static')"):
		return oneRow([]string{"exists"}, []driver.Value{false}), nil
	case strings.Contains(query, "FROM dns_zones WHERE domain_id=$1"):
		return emptyRows([]string{"id"}), nil
	case strings.Contains(query, "SELECT id FROM dns_zones WHERE id=$1 FOR UPDATE"):
		return oneRow([]string{"id"}, []driver.Value{c.state.zoneID.String()}), nil
	case strings.Contains(query, "FROM system_settings WHERE key"):
		if c.state.fleetNameserver == "" {
			return emptyRows([]string{"value"}), nil
		}
		doc := `{"version":1,"revision":1,"entries":[{"name":"` + c.state.fleetNameserver + `","node_id":"` + uuid.NewString() + `"}]}`
		return oneRow([]string{"value"}, []driver.Value{doc}), nil
	case strings.Contains(query, "FROM dns_cluster_tombstones"):
		// No earlier deletion of the zone is pending.
		return oneRow([]string{"exists"}, []driver.Value{false}), nil
	case strings.Contains(query, "INSERT INTO dns_zones"):
		c.state.mu.Lock()
		c.state.zoneWasCreated = true
		c.state.mu.Unlock()
		now := time.Now().UTC()
		return oneRow(
			[]string{"id", "domain_id", "status", "nameservers", "admin_email", "serial", "refresh", "retry", "expire", "minimum_ttl", "created_at", "updated_at"},
			[]driver.Value{c.state.zoneID.String(), c.state.domainID.String(), models.DnsZoneStatusActive, "{" + c.state.fleetNameserver + ".}",
				"admin.example.test.", int64(1), int64(3600), int64(900), int64(1209600), int64(300), now, now},
		), nil
	case strings.Contains(query, "INSERT INTO dns_records"):
		c.state.mu.Lock()
		c.state.recordWasCreated = true
		c.state.mu.Unlock()
		return oneRow(
			[]string{"id", "created_at", "updated_at"},
			[]driver.Value{c.state.recordID.String(), time.Now().UTC(), time.Now().UTC()},
		), nil
	default:
		return emptyRows([]string{"id"}), nil
	}
}

func (c *dnsSerialFailureConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "INSERT INTO dns_records") && strings.Contains(query, "'NS'") {
		c.state.mu.Lock()
		defer c.state.mu.Unlock()
		c.state.nsAutoSeedCreateCall++
		if c.state.failNSAutoSeed {
			return nil, errors.New("forced dns NS auto-seed failure")
		}
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(query, "UPDATE dns_zones SET serial = serial + 1") {
		c.state.mu.Lock()
		c.state.incrementCalls++
		c.state.mu.Unlock()
		return nil, errors.New("forced dns serial bump failure")
	}
	return driver.RowsAffected(0), nil
}

type dnsSerialRows struct {
	columns []string
	values  [][]driver.Value
	index   int
}

func oneRow(columns []string, values []driver.Value) *dnsSerialRows {
	return &dnsSerialRows{columns: columns, values: [][]driver.Value{values}}
}

func emptyRows(columns []string) *dnsSerialRows {
	return &dnsSerialRows{columns: columns}
}

func (r *dnsSerialRows) Columns() []string {
	return r.columns
}

func (r *dnsSerialRows) Close() error {
	return nil
}

func (r *dnsSerialRows) Next(dest []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.index])
	r.index++
	return nil
}

var (
	_ driver.QueryerContext = (*dnsSerialFailureConn)(nil)
	_ driver.ExecerContext  = (*dnsSerialFailureConn)(nil)
)
