package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Caller owns the placed account row lock. Replayed samples may fill
// history, but must never lower a live counter or undo a suspension.
func recordTraffic(ctx context.Context, tx *sql.Tx, id uuid.UUID, t *models.Traffic) (bool, error) {
	now := time.Now().UTC()
	current := now.Format("2006-01")
	if t == nil {
		var exists bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM account_traffic WHERE account_id=$1 AND month=$2)", id, current).Scan(&exists)
		return !exists, err
	}
	first := now.AddDate(0, 0, 1-now.Day())
	if t.Month > current || t.Month < first.AddDate(0, -11, 0).Format("2006-01") {
		return false, nil
	}
	if t.Month == current && t.PreviousBytes > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_traffic(account_id,month,used_bytes) VALUES($1,$2,$3)
 ON CONFLICT(account_id,month) DO UPDATE SET used_bytes=excluded.used_bytes
 WHERE account_traffic.used_bytes < excluded.used_bytes`, id, first.AddDate(0, -1, 0).Format("2006-01"), t.PreviousBytes); err != nil {
			return false, err
		}
	}
	if t.Sites == nil {
		t.Sites = map[string]int64{}
	}
	sites, err := json.Marshal(t.Sites)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO account_traffic(account_id,month,used_bytes,sites) VALUES($1,$2,$3,$4)
 ON CONFLICT(account_id,month) DO UPDATE SET used_bytes=excluded.used_bytes,sites=excluded.sites
 WHERE account_traffic.used_bytes<=excluded.used_bytes`, id, t.Month, t.Bytes, string(sites))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 || t.Month != current {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM account_traffic WHERE account_id=$1 AND month<$2", id, first.AddDate(0, -11, 0).Format("2006-01"))
	return true, err
}
