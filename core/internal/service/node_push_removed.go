package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// nodeListTimeout bounds reading what a node holds before a replay.
const nodeListTimeout = 30 * time.Second

// missedRemovals returns the domains of the account that its node still has
// although the panel removed them. One that was parked on a static site
// names that site for good, and the node then refuses to turn the site off.
// Domains the panel never had are not among them: those are orphans for the
// operator to decide about.
//
// Only an account that has or had a static site is asked for; nothing else
// in a replay depends on a domain that is gone.
func (s *NodePushService) missedRemovals(ctx context.Context, nodeID uuid.UUID, accountID uuid.UUID) ([]models.Domain, error) {
	if s.inventory == nil {
		return nil, nil
	}
	static, err := s.statics.AccountHasAny(ctx, accountID)
	if err != nil || !static {
		return nil, err
	}
	names, err := s.inventory.nodeDomains(ctx, nodeID, accountID)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	return s.domains.ListRemovedByNames(ctx, accountID, names)
}

// nodeDomains lists the names of the domains nodeID holds for accountID.
func (p *ApplyChangePusher) nodeDomains(ctx context.Context, nodeID, accountID uuid.UUID) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeListTimeout)
	defer cancel()
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	resp, err := client.ListResources(ctx)
	if err != nil {
		return nil, fmt.Errorf("list what node %s holds: %w", nodeID, err)
	}
	var names []string
	for _, ref := range resp.GetResources() {
		if ref.GetResourceType() == "domain" && ref.GetTenantId() == accountID.String() {
			names = append(names, ref.GetResourceId())
		}
	}
	return names, nil
}

// Dedicated aliases are part of the target vhost, so retire stale sites
// before pushing any target that may claim their names. Hosting accounts
// must first remove or move parked domains before removing their sites.
func removalEvents(account *models.Account, nodeID uuid.UUID, removed []models.Domain) (first, later []Event) {
	for i := range removed {
		e := Event{Type: EventDomainDeleted, AccountID: account.ID, NodeID: &nodeID, Domain: &removed[i]}
		if account.Kind == models.KindStatic || removed[i].Type == models.DomainTypeParked {
			first = append(first, e)
		} else {
			later = append(later, e)
		}
	}
	return first, later
}
