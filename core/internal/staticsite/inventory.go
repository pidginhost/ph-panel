package staticsite

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Inventory only names the current release and path-bound file digests.
type Inventory struct {
	Format   string `json:"format"`
	Base     string `json:"base"`
	Hashes   string `json:"hashes"`
	Complete bool   `json:"complete"`
}

func inventoryResponse(resp *agentv1.ListSiteReleasesResponse) (*Inventory, error) {
	if resp.GetInventoryFormat() != "phd1" {
		return nil, ErrNodeUnsupported
	}
	base, hashes := resp.GetInventoryBase(), resp.GetInventoryHashes()
	id, err := uuid.Parse(base)
	if (base != "" && (err != nil || id == uuid.Nil || id.String() != base)) ||
		(base == "" && len(hashes) != 0) || (resp.GetInventoryComplete() && len(hashes) == 0) ||
		len(hashes)%sha256.Size != 0 || len(hashes) > MaxEntries*sha256.Size {
		return nil, ErrNodeUnavailable
	}
	return &Inventory{Format: "phd1", Base: base, Hashes: base64.StdEncoding.EncodeToString(hashes), Complete: resp.GetInventoryComplete()}, nil
}

// Inventory checks the same account, site and node constraints as Open.
// It never creates an upload ticket or modifies the release catalog.
func (s *Service) Inventory(ctx context.Context, d *models.Domain) (*Inventory, error) {
	if !eligible(d) {
		return nil, ErrNotEligible
	}
	account, err := s.account(ctx, d)
	if err != nil {
		return nil, err
	}
	if account.EffectiveStatus() != models.StatusActive {
		return nil, ErrAccountSuspended
	}
	if !s.available(ctx, account) {
		return nil, ErrNodeUnsupported
	}
	site, err := repo.NewStaticSiteRepo(s.db).Find(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	if site == nil {
		return nil, ErrStaticSiteOff
	}
	var response *agentv1.ListSiteReleasesResponse
	err = s.onNode(ctx, nodeOf(account), 45*time.Second, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		got, err := client.ListReleases(ctx, &agentv1.ListSiteReleasesRequest{TenantId: account.ID.String(), Domain: d.Name, InventoryOnly: true})
		response = got
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNodeUnavailable, err)
	}
	return inventoryResponse(response)
}
