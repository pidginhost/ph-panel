package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ---------------------------------------------------------------------------
// DnsZoneRepo
// ---------------------------------------------------------------------------

type DnsZoneRepo struct {
	db *sql.DB
}

func NewDnsZoneRepo(db *sql.DB) *DnsZoneRepo {
	return &DnsZoneRepo{db: db}
}

const zoneColumns = `id, domain_id, status, nameservers, admin_email, serial, refresh, retry, expire, minimum_ttl, created_at, updated_at`

func scanZone(row interface {
	Scan(dest ...interface{}) error
}) (*models.DnsZone, error) {
	z := &models.DnsZone{}
	err := row.Scan(&z.ID, &z.DomainID, &z.Status, &z.Nameservers, &z.AdminEmail,
		&z.Serial, &z.Refresh, &z.Retry, &z.Expire, &z.MinimumTTL, &z.CreatedAt, &z.UpdatedAt)
	return z, err
}

func (r *DnsZoneRepo) FindByDomainID(ctx context.Context, domainID uuid.UUID) (*models.DnsZone, error) {
	return r.FindByDomainIDTx(ctx, r.db, domainID)
}

// FindByDomainIDTx is FindByDomainID in the caller's transaction.
func (r *DnsZoneRepo) FindByDomainIDTx(ctx context.Context, q DBTX, domainID uuid.UUID) (*models.DnsZone, error) {
	return findZoneByDomainID(ctx, q, domainID, "")
}

// LockByDomainIDTx is FindByDomainIDTx, taking the row lock that record
// changes in the zone hold until tx ends.
func (r *DnsZoneRepo) LockByDomainIDTx(ctx context.Context, tx *sql.Tx, domainID uuid.UUID) (*models.DnsZone, error) {
	return findZoneByDomainID(ctx, tx, domainID, " FOR UPDATE")
}

func findZoneByDomainID(ctx context.Context, q DBTX, domainID uuid.UUID, lock string) (*models.DnsZone, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+zoneColumns+` FROM dns_zones WHERE domain_id=$1`+lock, domainID)
	z, err := scanZone(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return z, err
}

func (r *DnsZoneRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DnsZone, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+zoneColumns+` FROM dns_zones WHERE id=$1`, id)
	z, err := scanZone(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return z, err
}

func (r *DnsZoneRepo) ListByDomainIDs(ctx context.Context, domainIDs []uuid.UUID) ([]models.DnsZone, error) {
	if len(domainIDs) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+zoneColumns+` FROM dns_zones WHERE domain_id = ANY($1) ORDER BY created_at`,
		pq.Array(domainIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var zones []models.DnsZone
	for rows.Next() {
		z, err := scanZone(rows)
		if err != nil {
			return nil, err
		}
		zones = append(zones, *z)
	}
	return zones, rows.Err()
}

func (r *DnsZoneRepo) Create(ctx context.Context, z *models.DnsZone) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO dns_zones (domain_id, status, nameservers, admin_email, serial, refresh, retry, expire, minimum_ttl)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 RETURNING id, created_at, updated_at`,
		z.DomainID, z.Status, pq.Array(nonNilStrings(z.Nameservers)), z.AdminEmail,
		z.Serial, z.Refresh, z.Retry, z.Expire, z.MinimumTTL,
	).Scan(&z.ID, &z.CreatedAt, &z.UpdatedAt)
}

// CreateWithApexNS stores z with nameservers as both its NS set and its
// apex NS records, in one transaction, and returns the stored zone. When
// the domain already has a zone, that zone is returned as it is and
// nothing is written.
func (r *DnsZoneRepo) CreateWithApexNS(ctx context.Context, z *models.DnsZone, nameservers []string) (*models.DnsZone, error) {
	return r.CreateWithApexNSTx(ctx, r.db, z, nameservers)
}

// CreateWithApexNSTx is CreateWithApexNS in the caller's transaction when
// q is one; on a *sql.DB it opens and commits its own.
func (r *DnsZoneRepo) CreateWithApexNSTx(ctx context.Context, q DBTX, z *models.DnsZone, nameservers []string) (*models.DnsZone, error) {
	var stored *models.DnsZone
	err := inTx(ctx, q, func(tx DBTX) error {
		created, err := scanZone(tx.QueryRowContext(ctx,
			`INSERT INTO dns_zones (domain_id, status, nameservers, admin_email, serial, refresh, retry, expire, minimum_ttl)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			 ON CONFLICT (domain_id) DO NOTHING
			 RETURNING `+zoneColumns,
			z.DomainID, z.Status, pq.Array(nonNilStrings(nameservers)), z.AdminEmail,
			z.Serial, z.Refresh, z.Retry, z.Expire, z.MinimumTTL,
		))
		if errors.Is(err, sql.ErrNoRows) {
			// A concurrent creator committed first; under READ COMMITTED this
			// statement sees its row.
			stored, err = scanZone(tx.QueryRowContext(ctx,
				`SELECT `+zoneColumns+` FROM dns_zones WHERE domain_id=$1`, z.DomainID))
			if err != nil {
				return fmt.Errorf("load existing DNS zone: %w", err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("insert DNS zone: %w", err)
		}
		for _, ns := range nameservers {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO dns_records (zone_id, type, name, content, ttl)
				 VALUES ($1, 'NS', '@', $2, 3600)
				 ON CONFLICT (zone_id, type, name, content, priority) DO NOTHING`,
				created.ID, ns); err != nil {
				return fmt.Errorf("insert apex NS %s: %w", ns, err)
			}
		}
		stored = created
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// nonNilStrings returns a non-nil slice so pq.Array writes an empty PostgreSQL
// array ('{}') instead of NULL. dns_zones.nameservers is NOT NULL with a '{}'
// default, but an explicit NULL bind skips the default and violates the
// constraint; callers that leave Nameservers unset rely on the empty default.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (r *DnsZoneRepo) Update(ctx context.Context, z *models.DnsZone) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE dns_zones SET status=$2, nameservers=$3, admin_email=$4,
		 refresh=$5, retry=$6, expire=$7, minimum_ttl=$8, updated_at=NOW()
		 WHERE id=$1`,
		z.ID, z.Status, pq.Array(nonNilStrings(z.Nameservers)), z.AdminEmail,
		z.Refresh, z.Retry, z.Expire, z.MinimumTTL,
	)
	return err
}

func (r *DnsZoneRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM dns_zones WHERE id=$1`, id)
	return err
}

func (r *DnsZoneRepo) IncrementSerial(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE dns_zones SET serial = serial + 1, updated_at = NOW() WHERE id=$1`, id)
	return err
}

func (r *DnsZoneRepo) UpdateNameservers(ctx context.Context, id uuid.UUID, nameservers []string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE dns_zones SET nameservers=$2, updated_at=NOW() WHERE id=$1`,
		id, pq.Array(nonNilStrings(nameservers)))
	return err
}

// dnsFleetActivationLock names the transaction advisory lock that
// serializes DNS cluster inventory changes: zone creation, fleet
// nameserver edits and their capacity reservations.
const dnsFleetActivationLock = "dns_fleet_activation"

// LockDNSFleetActivation takes the exclusive DNS fleet activation lock
// until tx ends.
func LockDNSFleetActivation(ctx context.Context, tx DBTX) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, dnsFleetActivationLock); err != nil {
		return fmt.Errorf("lock DNS fleet changes: %w", err)
	}
	return nil
}

// WithDNSFleetActivationLock runs fn in a READ COMMITTED transaction that
// holds the DNS fleet activation lock, and commits when fn succeeds. The
// lock is the first statement, so every read in fn sees changes committed
// by the previous holder. (A REPEATABLE READ snapshot would be taken
// before the lock wait and miss them.)
func WithDNSFleetActivationLock(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	return inTx(ctx, db, func(q DBTX) error {
		tx := q.(*sql.Tx)
		if err := LockDNSFleetActivation(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// ---------------------------------------------------------------------------
// DnsRecordRepo
// ---------------------------------------------------------------------------

type DnsRecordRepo struct {
	db         *sql.DB
	query      DBTX
	lockedZone uuid.UUID
}

func NewDnsRecordRepo(db *sql.DB) *DnsRecordRepo {
	return &DnsRecordRepo{db: db, query: db}
}

// NewDnsRecordRepoTx returns the repository a WithZoneLock callback gets, on
// the caller's transaction. tx must have created the zone or hold its row lock.
func NewDnsRecordRepoTx(tx *sql.Tx, zoneID uuid.UUID) *DnsRecordRepo {
	return &DnsRecordRepo{query: tx, lockedZone: zoneID}
}

// WithZoneLock serializes a read/plan/write pass with all record mutations
// in the zone. Row locks alone do not protect an empty DNS slot from inserts.
// The callback must use the supplied repository and emit events after commit.
func (r *DnsRecordRepo) WithZoneLock(ctx context.Context, zoneID uuid.UUID, fn func(*DnsRecordRepo) error) error {
	return r.withZoneLock(ctx, zoneID, false, fn)
}

// withZoneLock is WithZoneLock, taking the DNS fleet activation lock
// before the zone lock when fleet is set.
func (r *DnsRecordRepo) withZoneLock(ctx context.Context, zoneID uuid.UUID, fleet bool, fn func(*DnsRecordRepo) error) error {
	if r.lockedZone != uuid.Nil {
		if r.lockedZone != zoneID {
			return fmt.Errorf("DNS transaction for zone %s cannot write zone %s", r.lockedZone, zoneID)
		}
		return fn(r)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin DNS transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if fleet {
		if err := LockDNSFleetActivation(ctx, tx); err != nil {
			return err
		}
	}
	var id uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT id FROM dns_zones WHERE id=$1 FOR UPDATE`, zoneID).Scan(&id); err != nil {
		return fmt.Errorf("lock DNS zone %s: %w", zoneID, err)
	}
	if err := fn(&DnsRecordRepo{db: r.db, query: tx, lockedZone: zoneID}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit DNS zone %s: %w", zoneID, err)
	}
	return nil
}

// LockDomain reloads policy after a reconcile acquires its zone lock, then
// keeps it stable until commit. Call only on the WithZoneLock repository.
func (r *DnsRecordRepo) LockDomain(ctx context.Context) (*models.Domain, error) {
	return scanDomain(r.query.QueryRowContext(ctx,
		`SELECT `+domainColumns+` FROM domains
		 WHERE id = (SELECT domain_id FROM dns_zones WHERE id=$1) FOR SHARE`, r.lockedZone))
}

// LockAccountDNSNode keeps placement stable until the DNS transaction commits.
// A running migration has not committed its DNS cutover yet.
// Call only on the WithZoneLock repository, after LockDomain.
func (r *DnsRecordRepo) LockAccountDNSNode(ctx context.Context, accountID uuid.UUID) (*uuid.UUID, error) {
	var nodeID *uuid.UUID
	var migrating bool
	err := r.query.QueryRowContext(ctx, `SELECT node_id,
		EXISTS (SELECT 1 FROM account_migrations WHERE account_id=$1 AND status='running')
		FROM accounts WHERE id=$1 FOR SHARE`, accountID).Scan(&nodeID, &migrating)
	if migrating {
		return nil, err
	}
	return nodeID, err
}

// Nodes and Subdomains read placement and live names on the locked zone's
// transaction, without waiting for a second connection from the pool.
func (r *DnsRecordRepo) Nodes() *NodeRepo           { return NewNodeRepo(r.query) }
func (r *DnsRecordRepo) Subdomains() *SubdomainRepo { return NewSubdomainRepo(r.query) }

// Query is the connection this repository reads through: inside WithZoneLock,
// the locked zone's transaction.
func (r *DnsRecordRepo) Query() DBTX { return r.query }

// IncrementZoneSerial commits the serial with the records in a WithZoneLock pass.
func (r *DnsRecordRepo) IncrementZoneSerial(ctx context.Context) error {
	_, err := r.query.ExecContext(ctx, `UPDATE dns_zones SET serial=serial+1, updated_at=NOW() WHERE id=$1`, r.lockedZone)
	return err
}

const recordColumns = `id, zone_id, type, name, content, ttl, priority, comment, managed, created_at, updated_at`

func scanRecord(row interface {
	Scan(dest ...interface{}) error
}) (*models.DnsRecord, error) {
	r := &models.DnsRecord{}
	err := row.Scan(&r.ID, &r.ZoneID, &r.Type, &r.Name, &r.Content,
		&r.TTL, &r.Priority, &r.Comment, &r.Managed, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func (r *DnsRecordRepo) ListByZone(ctx context.Context, zoneID uuid.UUID) ([]models.DnsRecord, error) {
	rows, err := r.query.QueryContext(ctx,
		`SELECT `+recordColumns+` FROM dns_records WHERE zone_id=$1 ORDER BY type, name`, zoneID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var records []models.DnsRecord
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, *rec)
	}
	return records, rows.Err()
}

func (r *DnsRecordRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DnsRecord, error) {
	row := r.query.QueryRowContext(ctx,
		`SELECT `+recordColumns+` FROM dns_records WHERE id=$1`, id)
	rec, err := scanRecord(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return rec, err
}

func (r *DnsRecordRepo) Create(ctx context.Context, rec *models.DnsRecord) error {
	return r.WithZoneLock(ctx, rec.ZoneID, func(records *DnsRecordRepo) error {
		return records.create(ctx, rec)
	})
}

func (r *DnsRecordRepo) create(ctx context.Context, rec *models.DnsRecord) error {
	// Idempotent on the unique (zone_id, type, name, content, priority) identity:
	// a concurrent/repeated insert of the same record is a no-op that returns the
	// existing row, so duplicate identical records can never accumulate (they
	// break the agent's knot zone-set). Round-robin records differ in content,
	// and MX/SRV records differ in priority, so all of those remain distinct rows.
	// On a successful insert the row stored IS rec's values, so we only
	// need the DB-generated id/timestamps back. The full-row reload below
	// is reserved for the conflict path, where rec's attempted values were
	// discarded in favour of the pre-existing row.
	err := r.query.QueryRowContext(ctx,
		`INSERT INTO dns_records (zone_id, type, name, content, ttl, priority, comment, managed)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (zone_id, type, name, content, priority) DO NOTHING
		 RETURNING id, created_at, updated_at`,
		rec.ZoneID, rec.Type, rec.Name, rec.Content, rec.TTL, rec.Priority, rec.Comment, rec.Managed,
	).Scan(&rec.ID, &rec.CreatedAt, &rec.UpdatedAt)
	if err == sql.ErrNoRows {
		// Identical record already present — load the FULL existing row so the
		// caller sees the persisted ttl/comment, not the (discarded) attempted
		// values. Identity columns already match what was passed in.
		row := r.query.QueryRowContext(ctx,
			`SELECT `+recordColumns+` FROM dns_records
			 WHERE zone_id = $1 AND type = $2 AND name = $3 AND content = $4 AND priority = $5`,
			rec.ZoneID, rec.Type, rec.Name, rec.Content, rec.Priority)
		existing, err := scanRecord(row)
		if err != nil {
			return err
		}
		*rec = *existing
		return nil
	}
	return err
}

func (r *DnsRecordRepo) Update(ctx context.Context, rec *models.DnsRecord) error {
	return r.WithZoneLock(ctx, rec.ZoneID, func(records *DnsRecordRepo) error {
		return records.update(ctx, rec)
	})
}

func (r *DnsRecordRepo) update(ctx context.Context, rec *models.DnsRecord) error {
	_, err := r.query.ExecContext(ctx,
		`UPDATE dns_records SET type=$2, name=$3, content=$4, ttl=$5, priority=$6, comment=$7, managed=$8, updated_at=NOW()
		 WHERE id=$1`,
		rec.ID, rec.Type, rec.Name, rec.Content, rec.TTL, rec.Priority, rec.Comment, rec.Managed,
	)
	return err
}

func (r *DnsRecordRepo) Delete(ctx context.Context, id uuid.UUID) error {
	record, err := r.FindByID(ctx, id)
	if err != nil || record == nil {
		return err
	}
	return r.WithZoneLock(ctx, record.ZoneID, func(records *DnsRecordRepo) error {
		_, err := records.query.ExecContext(ctx, `DELETE FROM dns_records WHERE id=$1`, id)
		return err
	})
}

func (r *DnsRecordRepo) DeleteByZone(ctx context.Context, zoneID uuid.UUID) error {
	return r.WithZoneLock(ctx, zoneID, func(records *DnsRecordRepo) error {
		_, err := records.query.ExecContext(ctx, `DELETE FROM dns_records WHERE zone_id=$1`, zoneID)
		return err
	})
}

func (r *DnsRecordRepo) CountByZone(ctx context.Context, zoneID uuid.UUID) (int, error) {
	var count int
	err := r.query.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dns_records WHERE zone_id=$1`, zoneID).Scan(&count)
	return count, err
}
