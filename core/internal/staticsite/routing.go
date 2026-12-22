package staticsite

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// readRouting keeps the database snapshot authoritative during a concurrent deploy.
// A single-site lookup still reads the live version even before nginx reloads.
func readRouting(ctx context.Context, client agentv1.SiteServiceClient, tenant string, rows []Summary) error {
	var names []string
	index := make(map[string]*Summary, len(rows))
	for i := range rows {
		if rows[i].Live != nil {
			names = append(names, rows[i].Domain)
			index[rows[i].Domain] = &rows[i]
		}
	}
	if len(names) == 1 {
		return readSingleRouting(ctx, client, tenant, rows)
	}
	for batch := range slices.Chunk(names, 1000) {
		resp, err := client.ListSiteRouting(ctx, &agentv1.ListSiteRoutingRequest{TenantId: tenant, Domains: batch})
		if status.Code(err) == codes.Unimplemented {
			return readSingleRouting(ctx, client, tenant, rows)
		}
		if err != nil {
			return err
		}
		for _, r := range resp.GetSites() {
			row := index[r.GetDomain()]
			if row != nil && r.GetReleaseId() == row.Live.String() {
				switch r.GetSpaSource() {
				case "auto", "panel", "file":
					row.SPASource = r.GetSpaSource()
				}
			}
		}
	}
	return nil
}

// Older agents have only GetSite. Keep all reads under the original deadline.
func readSingleRouting(ctx context.Context, client agentv1.SiteServiceClient, tenant string, rows []Summary) error {
	for i, site := range rows {
		if site.Live == nil {
			continue
		}
		resp, err := client.GetSite(ctx, &agentv1.GetSiteRequest{TenantId: tenant, Domain: site.Domain})
		if err != nil {
			return err
		}
		if resp.GetLive().GetId() == site.Live.String() {
			rows[i].SPASource = resp.GetSettings().GetSpaSource()
		}
	}
	return nil
}
