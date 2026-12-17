package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var ErrNotOnStatic = errors.New("not_available_on_static")

func staticNodeReady(n *models.Node, h *models.NodeHealth, cutoff time.Time) bool {
	return n.Status == models.NodeStatusActive && n.RevokedAt == nil && n.AgentURL != "" &&
		h != nil && h.ReceivedAt.After(cutoff) && h.HasCapability(models.StaticSitesCapability) && h.HasCapability(models.StaticProfileCapability)
}

// CheckPlacement also applies to destinations explicitly chosen by an operator.
// An existing hosting node can still be assigned before its first heartbeat.
func CheckPlacement(ctx context.Context, db repo.DBTX, n *models.Node, kind string) error {
	if err := checkNodeReady(ctx, db, n, kind); err != nil {
		return err
	}
	if kind == models.KindStatic && n.MaxAccounts > 0 {
		used, err := repo.NewNodeRepo(db).AccountCount(ctx, n.ID)
		if err != nil {
			return fmt.Errorf("count placement: %w", err)
		}
		if used >= n.MaxAccounts {
			return ErrNoEligibleNode
		}
	}
	return nil
}

// A restore to the current node needs no additional capacity.
func checkNodeReady(ctx context.Context, db repo.DBTX, n *models.Node, kind string) error {
	if n == nil {
		return ErrNoEligibleNode
	}
	if err := n.CheckKind(kind); err != nil {
		return err
	}
	if kind != models.KindStatic {
		return nil
	}
	h, err := repo.NewNodeHealthRepo(nil).GetTx(ctx, db, n.ID)
	if err != nil {
		return fmt.Errorf("read placement heartbeat: %w", err)
	}
	if !staticNodeReady(n, h, time.Now().Add(-2*time.Minute)) {
		return ErrNoEligibleNode
	}
	return nil
}

// ReserveStaticSlot locks before counting so concurrent creates cannot consume the same last slot.
func ReserveStaticSlot(ctx context.Context, tx *sql.Tx, id uuid.UUID) error {
	if _, err := tx.ExecContext(ctx, "SELECT id FROM nodes WHERE id=$1 FOR UPDATE", id); err != nil {
		return fmt.Errorf("lock placement: %w", err)
	}
	nodes := repo.NewNodeRepo(tx)
	n, err := nodes.FindByID(ctx, id)
	if err != nil {
		return fmt.Errorf("load placement: %w", err)
	}
	return CheckPlacement(ctx, tx, n, models.KindStatic)
}

func insertStaticDomain(ctx context.Context, tx *sql.Tx, d *models.Domain, mode string) error {
	if d.Type != models.DomainTypeMain && d.Type != models.DomainTypeAddon {
		return ErrNotOnStatic
	}
	d.MailRouting = models.DomainMailRoutingRemote
	d.MTASTSMode = models.MTASTSModeNone
	d.DocumentRoot = models.StaticDocumentRoot(d.Name)
	if err := repo.NewDomainRepo(tx).Create(ctx, d); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO static_sites (domain_id,spa_mode,canonical_name) VALUES($1,$2,$3)", d.ID, mode, d.Name)
	if err != nil {
		return fmt.Errorf("add static site: %w", err)
	}
	return nil
}
