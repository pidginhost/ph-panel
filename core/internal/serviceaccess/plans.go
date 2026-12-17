package serviceaccess

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const PlanNotAssignable Refusal = "plan_not_assignable"

// ReplacePlans is an explicit grant by the authenticated owner. Existing
// accounts keep their plan and can move back to the default after revocation.
func (m Management) ReplacePlans(ctx context.Context, id, owner uuid.UUID, ids []uuid.UUID) error {
	tx, err := m.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer Rollback(tx)
	var base uuid.UUID
	err = tx.QueryRowContext(ctx, "SELECT plan_id FROM service_clients WHERE id=$1 AND owner_id=$2 FOR UPDATE", id, owner).Scan(&base)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanNotAssignable
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM service_client_plans WHERE client_id=$1", id); err != nil {
		return err
	}
	if len(ids) > 0 {
		result, e := tx.ExecContext(ctx, `INSERT INTO service_client_plans(client_id,plan_id)
 SELECT $1,id FROM plans WHERE created_by=$2 AND kind='static' AND id<>$3 AND id=ANY($4::uuid[])`, id, owner, base, pq.Array(ids))
		if e != nil {
			return e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n != int64(len(ids)) {
			return PlanNotAssignable
		}
	}
	return tx.Commit()
}

type OfferedPlan struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Default bool      `json:"default"`
	Limits  Limits    `json:"limits"`
}

// Plans lists only the plans the owner explicitly made available here.
func (s *Accounts) Plans(ctx context.Context, c *models.ServiceClient) ([]OfferedPlan, error) {
	out := []OfferedPlan{}
	if c.OwnerID == uuid.Nil {
		return out, nil
	}
	if _, _, err := Allocation(ctx, s.DB, c); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT p.id,p.name,p.id=$1,p.max_domains,p.disk_space_mb,p.bandwidth_mb FROM plans p
 WHERE p.kind='static' AND p.created_by=$2 AND (p.id=$1 OR EXISTS
 (SELECT 1 FROM service_client_plans cp WHERE cp.client_id=$3 AND cp.plan_id=p.id))
 ORDER BY p.id=$1 DESC,p.name,p.id`, c.PlanID, c.OwnerID, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var p OfferedPlan
		if err := rows.Scan(&p.ID, &p.Name, &p.Default, &p.Limits.Sites, &p.Limits.DiskMB, &p.Limits.BandwidthMB); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Lock both the grant and the selected plan through the write. A credential
// cannot opt into a different owner's plan by sending its UUID.
func checkPlan(ctx context.Context, db repo.DBTX, c *models.ServiceClient, id uuid.UUID, l Limits) error {
	if c.OwnerID == uuid.Nil {
		return PlanNotAssignable
	}
	if id != c.PlanID {
		var grant uuid.UUID
		err := db.QueryRowContext(ctx, "SELECT plan_id FROM service_client_plans WHERE client_id=$1 AND plan_id=$2 FOR SHARE", c.ID, id).Scan(&grant)
		if errors.Is(err, sql.ErrNoRows) {
			return PlanNotAssignable
		}
		if err != nil {
			return err
		}
	}
	var p models.Plan
	err := db.QueryRowContext(ctx, `SELECT max_domains,disk_space_mb,bandwidth_mb FROM plans
 WHERE id=$1 AND created_by=$2 AND kind='static' FOR SHARE`, id, c.OwnerID).Scan(&p.MaxDomains, &p.DiskSpaceMB, &p.BandwidthMB)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanNotAssignable
	}
	if err != nil {
		return err
	}
	if !l.valid(&p) {
		return InvalidLimits
	}
	return nil
}
