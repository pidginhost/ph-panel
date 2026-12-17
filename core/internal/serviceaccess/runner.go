package serviceaccess

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type job struct {
	id, tenant, node uuid.UUID
	name, op, claim  string
	started          time.Time
	attempts         int
	suspended        bool
	disk             int64
}
type Runner struct {
	client  uuid.UUID
	db      *sql.DB
	wake    chan struct{}
	apply   func(context.Context, job) error
	inspect func(context.Context, job) (*agentv1.GetAccountStateResponse, error)
}

func NewRunner(db *sql.DB, push *service.ApplyChangePusher, replay *service.NodePushService) *Runner {
	r := &Runner{db: db, wake: make(chan struct{}, 8)}
	r.apply = func(ctx context.Context, j job) error {
		if j.op != "remove" {
			return replay.PushAccountState(ctx, j.tenant)
		}
		if err := service.NewAccountService(db, nil, nil).TerminateRecords(ctx, j.tenant, j.node); err != nil {
			return err
		}
		res, err := push.Push(ctx, j.node, &agentv1.ChangeRequest{TenantId: j.tenant.String(), Type: agentv1.ChangeType_DELETE, Change: &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{Id: j.tenant.String(), Username: j.name}}})
		if err != nil {
			return err
		}
		if !res.GetSuccess() {
			return errors.New("agent refused removal")
		}
		return nil
	}
	r.inspect = func(ctx context.Context, j job) (*agentv1.GetAccountStateResponse, error) {
		client, closeClient, err := push.SitesClient(ctx, j.node)
		if err != nil {
			return nil, err
		}
		state, err := client.GetAccountState(ctx, &agentv1.GetAccountStateRequest{TenantId: j.tenant.String()})
		return state, errors.Join(err, closeClient())
	}
	return r
}

func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
func (r *Runner) Start(ctx context.Context) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for ctx.Err() == nil {
				more, err := r.step(ctx)
				if err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "service account worker", "error", err)
				}
				if more && err == nil {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-r.wake:
				case <-time.After(5 * time.Second):
				}
			}
		})
	}
	wg.Wait()
}

func (r *Runner) claim(ctx context.Context) (job, error) {
	var j job
	j.claim = uuid.NewString()
	err := r.db.QueryRowContext(ctx, `UPDATE service_accounts s SET claimed_by=$1,claimed_at=now()
 WHERE s.id=(SELECT id FROM service_accounts WHERE operation<>'' AND next_attempt_at<=now() AND ($2::uuid IS NULL OR client_id=$2)
 AND (claimed_at IS NULL OR claimed_at<now()-interval '3 minutes')
 ORDER BY next_attempt_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING s.id,s.original_id,s.node_id,s.username,s.operation,s.operation_started_at,s.attempts,s.disk_mb`, j.claim, uuid.NullUUID{UUID: r.client, Valid: r.client != uuid.Nil}).Scan(
		&j.id, &j.tenant, &j.node, &j.name, &j.op, &j.started, &j.attempts, &j.disk)
	return j, err
}

func (j job) confirmed(st *agentv1.GetAccountStateResponse) bool {
	if st == nil {
		return false
	}
	if j.op == "remove" {
		return !st.Present
	}
	return st.Present && j.disk > 0 && st.DiskLimitMb == uint64(j.disk) &&
		((j.suspended && st.Suspended) || (!j.suspended && st.Serving))
}

func (r *Runner) prepare(ctx context.Context, j *job) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer Rollback(tx)
	// Lock in the same order as account changes and transfers.
	var current uuid.UUID
	if err := tx.QueryRowContext(ctx, "SELECT id FROM service_accounts WHERE id=$1 AND claimed_by=$2 AND operation_started_at=$3 FOR UPDATE", j.id, j.claim, j.started).Scan(&current); err != nil {
		return err
	}
	a, err := service.LockAccountForChange(ctx, tx, j.tenant)
	if errors.Is(err, service.ErrAccountNotFound) && j.op == "remove" {
		return nil
	}
	if err != nil {
		return err
	}
	if a.NodeID == nil {
		return NoCapacity
	}
	j.node = *a.NodeID
	j.suspended = a.EffectiveStatus() == models.StatusSuspended
	if a.OverrideDiskSpaceMB != nil {
		j.disk = *a.OverrideDiskSpaceMB
	}
	// Persist the current destination before the account FK can be cleared.
	res, err := tx.ExecContext(ctx, "UPDATE service_accounts SET node_id=$2 WHERE id=$1 AND claimed_by=$3 AND operation_started_at=$4", j.id, j.node, j.claim, j.started)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return Busy
	}
	return tx.Commit()
}
func (r *Runner) run(ctx context.Context, j job) string {
	if err := r.prepare(ctx, &j); err != nil {
		return "busy"
	}
	err := r.apply(ctx, j)
	if errors.Is(err, service.ErrAccountBusy) {
		return "busy"
	}
	// A failed push can include a certificate error unrelated to this tenant.
	state, readErr := r.inspect(ctx, j)
	if readErr != nil {
		return "node_unavailable"
	}
	if j.confirmed(state) {
		if j.op == "remove" && err != nil {
			var present bool
			if e := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM accounts WHERE id=$1)", j.tenant).Scan(&present); e != nil || present {
				return "removal_pending"
			}
		}
		return ""
	}
	if err != nil {
		return "push_failed"
	}
	return "not_confirmed"
}

func (r *Runner) step(ctx context.Context) (bool, error) {
	j, err := r.claim(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	work, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	reason := r.run(work, j)
	return true, r.finish(ctx, j, reason)
}
func (r *Runner) finish(ctx context.Context, j job, reason string) error {
	delay := [...]int{5, 15, 30, 60, 120}
	// Only the worker that holds this lease may finish the generation it saw.
	// A replacement operation keeps its own due time and retry budget.
	_, err := r.db.ExecContext(ctx, `UPDATE service_accounts SET claimed_by='',claimed_at=NULL,
 operation_error=CASE WHEN operation_started_at=$3 THEN $4 ELSE operation_error END,
 attempts=CASE WHEN operation_started_at!=$3 THEN attempts WHEN $4='' THEN 0 ELSE attempts+1 END,
 next_attempt_at=CASE WHEN operation_started_at!=$3 THEN next_attempt_at WHEN $4='' THEN NULL ELSE now()+make_interval(secs=>$5) END,
 removed_at=CASE WHEN operation_started_at=$3 AND $4='' AND operation='remove' THEN now() ELSE removed_at END,
 operation=CASE WHEN operation_started_at=$3 AND $4='' THEN '' ELSE operation END,
 operation_started_at=CASE WHEN operation_started_at=$3 AND $4='' THEN NULL ELSE operation_started_at END,
 updated_at=now() WHERE id=$1 AND claimed_by=$2`, j.id, j.claim, j.started, reason, delay[min(j.attempts, len(delay)-1)])
	return err
}
