package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	// ErrIPAddressExists reports an address already in a pool or used as a
	// node's own address.
	ErrIPAddressExists = errors.New("node ip address: address already in use")
	// ErrIPAddressAssigned reports a change refused while an account holds
	// the address.
	ErrIPAddressAssigned = errors.New("node ip address: address is assigned to an account")
	// ErrIPAddressNotFound reports an address that is not in the node's pool.
	ErrIPAddressNotFound = errors.New("node ip address: not found")
)

// NodeIPRepo manages the dedicated address pool of nodes.
type NodeIPRepo struct {
	db DBTX
}

func NewNodeIPRepo(db DBTX) *NodeIPRepo { return &NodeIPRepo{db: db} }

const nodeIPColumns = `id, node_id, host(address), hostname, account_id, released_at, created_at`

func scanNodeIP(row interface{ Scan(...any) error }) (*models.NodeIPAddress, error) {
	a := &models.NodeIPAddress{}
	if err := row.Scan(&a.ID, &a.NodeID, &a.Address, &a.Hostname, &a.AccountID, &a.ReleasedAt, &a.CreatedAt); err != nil {
		return nil, err
	}
	return a, nil
}

func (r *NodeIPRepo) query(ctx context.Context, q string, args ...any) ([]models.NodeIPAddress, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var out []models.NodeIPAddress
	for rows.Next() {
		a, err := scanNodeIP(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// List returns the node's pool, IPv4 first, with the main domain of each
// holder.
func (r *NodeIPRepo) List(ctx context.Context, nodeID uuid.UUID) ([]models.NodeIPAddress, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT n.id, n.node_id, host(n.address), n.hostname, n.account_id,
			n.released_at, n.created_at, coalesce(a.main_domain, '')
		FROM node_ip_addresses n LEFT JOIN accounts a ON a.id = n.account_id
		WHERE n.node_id=$1 ORDER BY family(n.address), n.address`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("list node ip addresses: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.NodeIPAddress
	for rows.Next() {
		var a models.NodeIPAddress
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Address, &a.Hostname, &a.AccountID,
			&a.ReleasedAt, &a.CreatedAt, &a.AccountDomain); err != nil {
			return nil, fmt.Errorf("scan node ip address: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ForAccount returns the addresses the account holds, IPv4 first. lock
// takes their row locks for the caller's transaction.
func (r *NodeIPRepo) ForAccount(ctx context.Context, accountID uuid.UUID, lock bool) ([]models.NodeIPAddress, error) {
	q := `SELECT ` + nodeIPColumns + ` FROM node_ip_addresses WHERE account_id=$1 ORDER BY family(address)`
	if lock {
		q += ` FOR UPDATE`
	}
	out, err := r.query(ctx, q, accountID)
	if err != nil {
		return nil, fmt.Errorf("load account ip addresses: %w", err)
	}
	return out, nil
}

// ByAccounts returns the addresses each of the accounts holds, IPv4 first.
func (r *NodeIPRepo) ByAccounts(ctx context.Context, accountIDs []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := map[uuid.UUID][]string{}
	if len(accountIDs) == 0 {
		return out, nil
	}
	list, err := r.query(ctx, `SELECT `+nodeIPColumns+` FROM node_ip_addresses
		WHERE account_id = ANY($1) ORDER BY family(address)`, pq.Array(accountIDs))
	if err != nil {
		return nil, fmt.Errorf("load account ip addresses: %w", err)
	}
	for _, a := range list {
		out[*a.AccountID] = append(out[*a.AccountID], a.Address)
	}
	return out, nil
}

// Add puts a canonical host address into the node's pool. It refuses an
// address in any pool or equal to a node's own address.
func (r *NodeIPRepo) Add(ctx context.Context, nodeID uuid.UUID, address, hostname string) (*models.NodeIPAddress, error) {
	var added *models.NodeIPAddress
	err := inTx(ctx, r.db, func(db DBTX) error {
		// Take the foreign key lock before the address lock, in the same
		// order as a concurrent admin edit of this node.
		var id uuid.UUID
		if err := db.QueryRowContext(ctx, "SELECT id FROM nodes WHERE id=$1 FOR KEY SHARE", nodeID).Scan(&id); err != nil {
			return fmt.Errorf("lock pool node: %w", err)
		}
		if err := lockNodeAddress(ctx, db, address); err != nil {
			return err
		}
		if err := checkNodeAddresses(ctx, db, address); err != nil {
			return err
		}
		a, err := scanNodeIP(db.QueryRowContext(ctx, `INSERT INTO node_ip_addresses (node_id, address, hostname)
		VALUES ($1, $2::inet, $3) RETURNING `+nodeIPColumns, nodeID, address, hostname))
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrIPAddressExists
		}
		if err != nil {
			return fmt.Errorf("add node ip address: %w", err)
		}
		added = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// The pool has a unique index but node addresses live in another table.
// Serialize both writers before checking the other table in a new statement.
func lockNodeAddress(ctx context.Context, db DBTX, address string) error {
	if _, err := db.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "node-address:"+address); err != nil {
		return fmt.Errorf("lock node address: %w", err)
	}
	return nil
}

// Legacy inventory addresses are text and may be mapped or expanded.
func canonicalAddress(raw string) string {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return ip.Unmap().String()
}

func checkNodeAddresses(ctx context.Context, db DBTX, address string) error {
	rows, err := db.QueryContext(ctx, "SELECT coalesce(ip_address,''),coalesce(ipv6_address,'') FROM nodes")
	if err != nil {
		return fmt.Errorf("check node addresses: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var v4, v6 string
		if err := rows.Scan(&v4, &v6); err != nil {
			return fmt.Errorf("read node addresses: %w", err)
		}
		if canonicalAddress(v4) == address || canonicalAddress(v6) == address {
			return ErrIPAddressExists
		}
	}
	return rows.Err()
}

func withNodeAddresses(ctx context.Context, db DBTX, v4, v6 string, write func(DBTX) error) error {
	return inTx(ctx, db, func(tx DBTX) error {
		for _, raw := range []string{v4, v6} {
			address := canonicalAddress(raw)
			if address == "" {
				continue
			}
			if err := lockNodeAddress(ctx, tx, address); err != nil {
				return err
			}
			var conflict bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM node_ip_addresses WHERE address=$1::inet)", address).Scan(&conflict); err != nil {
				return fmt.Errorf("check pool addresses: %w", err)
			}
			if conflict {
				return ErrIPAddressExists
			}
		}
		return write(tx)
	})
}

// SetHostname changes the reverse DNS name of a pool address.
func (r *NodeIPRepo) SetHostname(ctx context.Context, nodeID, id uuid.UUID, hostname string) (*models.NodeIPAddress, error) {
	a, err := scanNodeIP(r.db.QueryRowContext(ctx, `UPDATE node_ip_addresses SET hostname=$3
		WHERE id=$1 AND node_id=$2 RETURNING `+nodeIPColumns, id, nodeID, hostname))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrIPAddressNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("set node ip hostname: %w", err)
	}
	return a, nil
}

// Delete removes a free address from the node's pool.
func (r *NodeIPRepo) Delete(ctx context.Context, nodeID, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM node_ip_addresses
		WHERE id=$1 AND node_id=$2 AND account_id IS NULL`, id, nodeID)
	if err != nil {
		return fmt.Errorf("delete node ip address: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var held bool
	err = r.db.QueryRowContext(ctx, `SELECT account_id IS NOT NULL FROM node_ip_addresses
		WHERE id=$1 AND node_id=$2`, id, nodeID).Scan(&held)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrIPAddressNotFound
	case err != nil:
		return fmt.Errorf("delete node ip address: %w", err)
	}
	return ErrIPAddressAssigned
}

// HasFree reports whether the node's pool has an unheld address of the
// family (4 or 6).
func (r *NodeIPRepo) HasFree(ctx context.Context, nodeID uuid.UUID, family int) (bool, error) {
	var ok bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM node_ip_addresses
		WHERE node_id=$1 AND account_id IS NULL AND family(address)=$2)`, nodeID, family).Scan(&ok); err != nil {
		return false, fmt.Errorf("check free node ip address: %w", err)
	}
	return ok, nil
}

// Allocate gives the account a free address of the family (4 or 6) on its
// node: the one it held last if free, else the one released longest ago,
// never-used ones first. A concurrent allocation skips rows another
// transaction is taking. nil means the pool has none free.
func (r *NodeIPRepo) Allocate(ctx context.Context, nodeID, accountID uuid.UUID, family int) (*models.NodeIPAddress, error) {
	a, err := scanNodeIP(r.db.QueryRowContext(ctx, `UPDATE node_ip_addresses SET account_id=$2
		WHERE id = (SELECT id FROM node_ip_addresses
			WHERE node_id=$1 AND account_id IS NULL AND family(address)=$3
			ORDER BY last_account_id IS NOT DISTINCT FROM $2 DESC, released_at NULLS FIRST, address
			LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+nodeIPColumns, nodeID, accountID, family))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("allocate node ip address: %w", err)
	}
	return a, nil
}

// Release frees an address the account holds.
func (r *NodeIPRepo) Release(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE node_ip_addresses SET account_id=NULL WHERE id=$1`, id); err != nil {
		return fmt.Errorf("release node ip address: %w", err)
	}
	return nil
}
