package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// RuntimeRepo is the CRUD surface for the panel-side runtime
// catalog. Backs the admin /api/admin/runtimes endpoint set and the
// FleetPusher's authoritative SetRuntimes payload.
type RuntimeRepo struct {
	db *sql.DB
}

func NewRuntimeRepo(db *sql.DB) *RuntimeRepo {
	return &RuntimeRepo{db: db}
}

// "binary" is double-quoted because it is a non-reserved keyword in
// some PostgreSQL versions (16 rejects it bare in DDL even though
// 18 accepts it). Quoting keeps the column name portable across
// every Postgres major the panel runs on.
const runtimeColumns = `id, name, version, "binary", args, socket_type,
       packages, config_template, nsjail_profile, env, health_check, scope,
       created_at, updated_at`

// accountColumnsAs qualifies accountColumns with alias for a join. Deriving
// it keeps a joined read from dropping a column that scanAccount fills.
func accountColumnsAs(alias string) string {
	cols := strings.Split(accountColumns, ",")
	for i, col := range cols {
		cols[i] = alias + "." + strings.TrimSpace(col)
	}
	return strings.Join(cols, ", ")
}

// joinedRow hands scanAccount the leading account columns of a joined row
// and scans the columns after them into extra.
type joinedRow struct {
	rows  *sql.Rows
	extra []any
}

func (j joinedRow) Scan(dest ...any) error {
	return j.rows.Scan(append(dest, j.extra...)...)
}

const userColumnsWithAlias = `u.id, u.email, u.username, u.password_hash, u.role, u.parent_id, u.plan_id,
	u.display_name, u.status, u.last_login_at, u.totp_enabled, u.backup_codes,
	u.allowed_node_ids, u.created_at, u.updated_at`

// RuntimeAccountUsage is an account pinned to a runtime, enriched
// with the linked user and node labels so admin migration helpers can
// validate target scope and emit normal account update events.
type RuntimeAccountUsage struct {
	Account  models.Account
	User     models.User
	NodeName string
	Labels   []string
}

func (r *RuntimeRepo) scanRow(row interface {
	Scan(...any) error
}) (*models.Runtime, error) {
	var rt models.Runtime
	var packages, env, healthCheck []byte
	var args, scope pq.StringArray
	if err := row.Scan(
		&rt.ID, &rt.Name, &rt.Version, &rt.Binary, &args,
		&rt.SocketType, &packages, &rt.ConfigTemplate,
		&rt.NsjailProfile, &env, &healthCheck, &scope,
		&rt.CreatedAt, &rt.UpdatedAt,
	); err != nil {
		return nil, err
	}
	rt.Args = []string(args)
	rt.Scope = []string(scope)
	if len(packages) > 0 {
		if err := json.Unmarshal(packages, &rt.Packages); err != nil {
			return nil, fmt.Errorf("decode packages: %w", err)
		}
	}
	if len(env) > 0 {
		if err := json.Unmarshal(env, &rt.Env); err != nil {
			return nil, fmt.Errorf("decode env: %w", err)
		}
	}
	if len(healthCheck) > 0 {
		if err := json.Unmarshal(healthCheck, &rt.HealthCheck); err != nil {
			return nil, fmt.Errorf("decode health_check: %w", err)
		}
	}
	return &rt, nil
}

// List returns every row, sorted by (name, version) so the admin
// SPA renders a stable order.
func (r *RuntimeRepo) List(ctx context.Context) ([]models.Runtime, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+runtimeColumns+` FROM runtimes ORDER BY name, version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.Runtime
	for rows.Next() {
		rt, err := r.scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rt)
	}
	return out, rows.Err()
}

func (r *RuntimeRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Runtime, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+runtimeColumns+` FROM runtimes WHERE id=$1`, id)
	rt, err := r.scanRow(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return rt, nil
}

func (r *RuntimeRepo) FindByNameVersion(ctx context.Context, name, version string) (*models.Runtime, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+runtimeColumns+` FROM runtimes WHERE name=$1 AND version=$2`, name, version)
	rt, err := r.scanRow(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return rt, nil
}

// Create inserts a new row. Returns the generated id + timestamps in
// the passed-in struct.
func (r *RuntimeRepo) Create(ctx context.Context, rt *models.Runtime) error {
	pkgs, err := json.Marshal(orEmptyPackagesMap(rt.Packages))
	if err != nil {
		return fmt.Errorf("encode packages: %w", err)
	}
	envBytes, err := json.Marshal(orEmptyEnvMap(rt.Env))
	if err != nil {
		return fmt.Errorf("encode env: %w", err)
	}
	hcBytes, err := json.Marshal(rt.HealthCheck)
	if err != nil {
		return fmt.Errorf("encode health_check: %w", err)
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO runtimes (name, version, "binary", args, socket_type,
		                       packages, config_template, nsjail_profile, env,
		                       health_check, scope)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		 RETURNING id, created_at, updated_at`,
		rt.Name, rt.Version, rt.Binary, pq.StringArray(orEmptyStringSlice(rt.Args)),
		rt.SocketType, pkgs, rt.ConfigTemplate,
		rt.NsjailProfile, envBytes, hcBytes, pq.StringArray(orEmptyStringSlice(rt.Scope)),
	).Scan(&rt.ID, &rt.CreatedAt, &rt.UpdatedAt)
}

// Update mutates everything except (name, version) — the identity
// tuple is immutable; rename means delete + create.
func (r *RuntimeRepo) Update(ctx context.Context, rt *models.Runtime) error {
	pkgs, err := json.Marshal(orEmptyPackagesMap(rt.Packages))
	if err != nil {
		return fmt.Errorf("encode packages: %w", err)
	}
	envBytes, err := json.Marshal(orEmptyEnvMap(rt.Env))
	if err != nil {
		return fmt.Errorf("encode env: %w", err)
	}
	hcBytes, err := json.Marshal(rt.HealthCheck)
	if err != nil {
		return fmt.Errorf("encode health_check: %w", err)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE runtimes SET "binary"=$2, args=$3, socket_type=$4,
		                     packages=$5, config_template=$6, nsjail_profile=$7,
		                     env=$8, health_check=$9, scope=$10, updated_at=now()
		 WHERE id=$1`,
		rt.ID, rt.Binary, pq.StringArray(orEmptyStringSlice(rt.Args)), rt.SocketType,
		pkgs, rt.ConfigTemplate, rt.NsjailProfile, envBytes, hcBytes,
		pq.StringArray(orEmptyStringSlice(rt.Scope)),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *RuntimeRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM runtimes WHERE id=$1`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CountTenantsUsing reports how many active accounts use the given
// (name, version) tuple as their default or, for PHP, on an active
// domain. Used by the delete handler to refuse a drop that would
// orphan running tenants or per-domain pools.
func (r *RuntimeRepo) CountTenantsUsing(ctx context.Context, name, version string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*)
		   FROM accounts a
		  WHERE a.status != 'deleted'
		    AND (
		         (a.runtime_name = $1 AND a.runtime_version = $2)
		         OR (
		              $1 = 'php'
		              AND EXISTS (
		                  SELECT 1
		                    FROM domains d
		                   WHERE d.account_id = a.id
		                     AND d.status != 'deleted'
		                     AND d.php_version = $2
		              )
		         )
		    )`, name, version).Scan(&count)
	return count, err
}

// CountAccountsUsingRuntimeOutsideScope reports active, placed
// accounts using (name, version) as their default or PHP domain
// override whose node would no longer receive that runtime under
// scope. Empty scope is fleet-wide and therefore excludes nobody.
func (r *RuntimeRepo) CountAccountsUsingRuntimeOutsideScope(ctx context.Context, name, version string, scope []string) (int, error) {
	if len(scope) == 0 {
		return 0, nil
	}
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*)
		   FROM accounts a
		   JOIN nodes n ON n.id = a.node_id
		  WHERE a.status != 'deleted'
		    AND (
		         (a.runtime_name = $1 AND a.runtime_version = $2)
		         OR (
		              $1 = 'php'
		              AND EXISTS (
		                  SELECT 1
		                    FROM domains d
		                   WHERE d.account_id = a.id
		                     AND d.status != 'deleted'
		                     AND d.php_version = $2
		              )
		         )
		    )
		    AND NOT (n.labels && $3)`,
		name, version, pq.StringArray(scope),
	).Scan(&count)
	return count, err
}

// CountNodeAccountsOutsideRuntimeScope reports active accounts on a
// node whose default runtime or PHP domain override has a non-empty
// catalog scope that does not intersect labels. Built-in runtimes
// without catalog rows are fleet-wide and are not counted.
func (r *RuntimeRepo) CountNodeAccountsOutsideRuntimeScope(ctx context.Context, nodeID uuid.UUID, labels []string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*)
		   FROM accounts a
		  WHERE a.status != 'deleted'
		    AND a.node_id = $1
		    AND (
		         EXISTS (
		             SELECT 1
		               FROM runtimes rt
		              WHERE rt.name = a.runtime_name
		                AND rt.version = a.runtime_version
		                AND cardinality(rt.scope) > 0
		                AND NOT (rt.scope && $2)
		         )
		         OR EXISTS (
		             SELECT 1
		               FROM domains d
		               JOIN runtimes rt
		                 ON rt.name = 'php'
		                AND rt.version = d.php_version
		              WHERE d.account_id = a.id
		                AND d.status != 'deleted'
		                AND d.php_version != ''
		                AND cardinality(rt.scope) > 0
		                AND NOT (rt.scope && $2)
		         )
		    )`,
		nodeID, pq.StringArray(labels),
	).Scan(&count)
	return count, err
}

// ListAccountsUsingRuntime returns non-deleted accounts pinned to a
// runtime tuple. Used by the admin migration helper before deleting a
// runtime row.
func (r *RuntimeRepo) ListAccountsUsingRuntime(ctx context.Context, name, version string) ([]RuntimeAccountUsage, error) {
	return r.listAccountsUsingRuntime(ctx,
		`a.status != 'deleted'
		 AND a.runtime_name = $1
		 AND a.runtime_version = $2`,
		name, version,
	)
}

// ListAccountsUsingRuntimeOutsideScope returns pinned accounts whose
// current node would not receive this runtime under a proposed scope.
// Empty scope is fleet-wide and therefore has no affected accounts.
func (r *RuntimeRepo) ListAccountsUsingRuntimeOutsideScope(ctx context.Context, name, version string, scope []string) ([]RuntimeAccountUsage, error) {
	if len(scope) == 0 {
		return nil, nil
	}
	return r.listAccountsUsingRuntime(ctx,
		`a.status != 'deleted'
		 AND a.runtime_name = $1
		 AND a.runtime_version = $2
		 AND a.node_id IS NOT NULL
		 AND NOT (COALESCE(n.labels, '{}'::text[]) && $3)`,
		name, version, pq.StringArray(scope),
	)
}

func (r *RuntimeRepo) listAccountsUsingRuntime(ctx context.Context, where string, args ...any) ([]RuntimeAccountUsage, error) {
	// #nosec G202 -- `where` is internal-trusted (literal strings from sibling methods); all user-derived values flow through args/$placeholders
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+accountColumnsAs("a")+`, `+userColumnsWithAlias+`,
		        COALESCE(n.name, ''), COALESCE(n.labels, '{}'::text[])
		   FROM accounts a
		   JOIN users u ON u.id = a.user_id
		   LEFT JOIN nodes n ON n.id = a.node_id
		  WHERE `+where+`
		  ORDER BY u.username`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []RuntimeAccountUsage
	for rows.Next() {
		var user models.User
		var nodeName string
		var labels pq.StringArray
		account, err := scanAccount(joinedRow{rows: rows, extra: []any{
			&user.ID, &user.Email, &user.Username, &user.PasswordHash, &user.Role, &user.ParentID,
			&user.PlanID, &user.DisplayName, &user.Status, &user.LastLoginAt,
			&user.TOTPEnabled, &user.BackupCodes,
			&user.AllowedNodeIDs, &user.CreatedAt, &user.UpdatedAt,
			&nodeName, &labels,
		}})
		if err != nil {
			return nil, err
		}
		out = append(out, RuntimeAccountUsage{
			Account:  *account,
			User:     user,
			NodeName: nodeName,
			Labels:   []string(labels),
		})
	}
	return out, rows.Err()
}

func orEmptyPackagesMap(m map[string][]string) map[string][]string {
	if m == nil {
		return map[string][]string{}
	}
	return m
}

func orEmptyEnvMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func orEmptyStringSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
