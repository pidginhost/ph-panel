package staticsite

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

type Summary struct {
	Domain      string     `json:"domain"`
	SPA         string     `json:"spa"`
	SPASource   string     `json:"spa_source,omitempty"`
	Canonical   *string    `json:"canonical"`
	Names       []string   `json:"names"`
	Live        *uuid.UUID `json:"live_release"`
	Certificate *time.Time `json:"certificate_expires_at"`
}

// Summaries reads a consistent snapshot of a static account, optionally
// narrowed to one domain. The node only supplies the effective SPA source.
func (s *Service) Summaries(ctx context.Context, account uuid.UUID, domain *uuid.UUID) ([]Summary, error) {
	rows, err := s.db.QueryContext(ctx, `
 SELECT d.name,s.spa_mode,NULLIF(s.canonical_name,''),d.ssl_expires_at,
        CASE WHEN s.confirmed THEN s.active_release END,a.node_id,
        ARRAY(SELECT p.name FROM domains p WHERE p.account_id=a.id AND p.alias_target_domain_id=d.id
              AND p.type='parked' AND p.status!='deleted' ORDER BY p.name)
 FROM accounts a JOIN domains d ON d.account_id=a.id JOIN static_sites s ON s.domain_id=d.id
 WHERE a.id=$1 AND a.kind='static' AND d.status!='deleted'
 AND ($2::uuid IS NULL OR d.id=$2) ORDER BY d.name`, account, domain)
	if err != nil {
		return nil, fmt.Errorf("read site summaries: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var node uuid.UUID
	out := []Summary{}
	live := false
	for rows.Next() {
		var row Summary
		if err := rows.Scan(&row.Domain, &row.SPA, &row.Canonical, &row.Certificate, &row.Live, &node, pq.Array(&row.Names)); err != nil {
			return nil, fmt.Errorf("read site summary: %w", err)
		}
		out = append(out, row)
		live = live || row.Live != nil
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list site summaries: %w", err)
	}
	if !live {
		return out, nil
	}
	// Use a single connection and deadline for the whole account. An
	// unavailable node must not hide the confirmed state in the database.
	err = s.onNode(ctx, node, s.nodeTimeout, func(ctx context.Context, client agentv1.SiteServiceClient) error {
		for i, site := range out {
			if site.Live == nil {
				continue
			}
			resp, err := client.GetSite(ctx, &agentv1.GetSiteRequest{TenantId: account.String(), Domain: site.Domain})
			if err != nil {
				return err
			}
			if resp.GetLive().GetId() == site.Live.String() {
				out[i].SPASource = resp.GetSettings().GetSpaSource()
			}
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, "read site routing settings", "account", account, "error", err)
	}
	return out, nil
}
