package serviceaccess

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const DeployRunning Refusal = "deploy_running"

// Transfer retries outside the transaction to let an applying deploy finish.
func (s *Accounts) Transfer(ctx context.Context, c *models.ServiceClient, ref, owner string) error {
	return s.TransferContact(ctx, c, ref, owner, nil)
}

func (s *Accounts) TransferContact(ctx context.Context, c *models.ServiceClient, ref, owner string, contact *models.AccountContact) error {
	var next models.AccountContact
	if contact != nil {
		if !contact.Normalize(true) {
			return Refusal("invalid_contact")
		}
		next = *contact
	}
	if !Identifier.MatchString(owner) {
		return Refusal("invalid_identifier")
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		err := s.transferOnce(wait, c, ref, owner, next)
		if err != nil && wait.Err() != nil && ctx.Err() == nil {
			return DeployRunning
		}
		if errors.Is(err, service.ErrAccountBusy) {
			return Busy
		}
		if !errors.Is(err, DeployRunning) {
			return err
		}
		select {
		case <-wait.Done():
			return DeployRunning
		case <-time.After(250 * time.Millisecond):
		}
	}
}
func (s *Accounts) transferOnce(ctx context.Context, c *models.ServiceClient, ref, owner string, next models.AccountContact) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer Rollback(tx)
	var prev, wanted string
	var id uuid.UUID
	err = tx.QueryRowContext(ctx, "SELECT owner,original_id,wanted FROM service_accounts WHERE client_id=$1 AND ref=$2 AND (removed_at IS NULL OR removed_at>=now()-interval '30 days') FOR UPDATE", c.ID, ref).Scan(&prev, &id, &wanted)
	if errors.Is(err, sql.ErrNoRows) {
		return Missing
	}
	if err != nil {
		return err
	}
	if wanted == "removed" {
		return RefUsed
	}
	if owner == prev {
		return nil
	}
	if err = repo.NewStaticSiteRepo(tx).LockOfAccount(ctx, id); err != nil {
		return err
	}
	a, err := service.LockAccountForChange(ctx, tx, id)
	if err != nil {
		return err
	}
	// Lock all tickets before checking claims. ClaimNext uses SKIP LOCKED.
	if _, err = tx.ExecContext(ctx, "SELECT id FROM static_deploys WHERE account_id=$1 ORDER BY id FOR UPDATE", id); err != nil {
		return err
	}
	var running bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM static_deploys WHERE account_id=$1 AND claimed_at>now()-interval '5 minutes')
 OR EXISTS(SELECT 1 FROM static_activations v JOIN domains d ON v.domain_id=d.id WHERE d.account_id=$1 AND v.running_until IS NOT NULL)
 OR EXISTS(SELECT 1 FROM static_sites s JOIN domains d ON d.id=s.domain_id WHERE d.account_id=$1
 AND NOT s.confirmed AND s.previous_document_root IS NOT NULL AND s.active_release IS NOT NULL)`, id).Scan(&running); err != nil {
		return err
	}
	if running {
		return DeployRunning
	}
	if _, err = tx.ExecContext(ctx, `UPDATE static_deploys SET
 ticket_hash=sha256(uuid_send(gen_random_uuid())),
 state=CASE WHEN state IN('pending','uploading','applying') THEN 'failed' ELSE state END,
 error_code=CASE WHEN state IN('pending','uploading','applying') THEN 'cancelled' ELSE error_code END,
 claimed_at=NULL,claimed_by='',updated_at=now() WHERE account_id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM api_tokens WHERE user_id=$1", a.UserID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE service_accounts SET owner=$2,updated_at=now() WHERE account_id=$1", id, owner); err != nil {
		return err
	}
	// Even a legacy transfer must clear the former customer's details.
	if err = repo.NewAccountRepo(tx).SetContact(ctx, id, next); err != nil {
		return err
	}
	// Changing owner changes which overlapping names are legal. Recheck
	// under the same advisory lock as an insert, before exposing any revocation.
	if err = repo.NewDomainRepo(tx).CheckTransferOwnership(ctx, id); err != nil {
		if errors.Is(err, domainname.ErrForeignOwner) {
			return Refusal("domain_overlap")
		}
		return err
	}
	return tx.Commit()
}
