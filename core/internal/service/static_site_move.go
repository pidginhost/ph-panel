package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ErrNodeLacksStaticSites refuses to place an account whose static site has
// a live version on a node that cannot serve it.
var ErrNodeLacksStaticSites = errors.New("the node does not serve static sites")

// CheckStaticSiteNode refuses nodeID with ErrNodeLacksStaticSites for an
// account with a live static site, unless the node reported the capability
// on a heartbeat no older than staleAfter. A site without a live version
// asks nothing of the node.
func CheckStaticSiteNode(ctx context.Context, db repo.DBTX, accountID, nodeID uuid.UUID, staleAfter time.Duration) error {
	live, err := repo.NewStaticSiteRepo(db).AccountHasLive(ctx, accountID)
	if err != nil || !live {
		return err
	}
	// GetTx reads through db only.
	health, err := repo.NewNodeHealthRepo(nil).GetTx(ctx, db, nodeID)
	if err != nil {
		return fmt.Errorf("read what node %s serves: %w", nodeID, err)
	}
	if health.IsStale(time.Now(), staleAfter) || !health.HasCapability(models.StaticSitesCapability) {
		return fmt.Errorf("%w: %s", ErrNodeLacksStaticSites, nodeID)
	}
	return nil
}
