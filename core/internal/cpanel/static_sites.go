package cpanel

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// StaticSite is a domain with static hosting on, or parked on one, and the
// folders, relative to the home, that it serves now and served before.
type StaticSite struct {
	Domain  string
	Folders []string
}

// StaticSiteReader lists the static sites of an account.
type StaticSiteReader func(ctx context.Context, accountID uuid.UUID) ([]StaticSite, error)

// AccountStaticSites reads them from the panel's database.
func AccountStaticSites(db *sql.DB) StaticSiteReader {
	return func(ctx context.Context, accountID uuid.UUID) ([]StaticSite, error) {
		rows, err := repo.NewStaticSiteRepo(db).AccountRoots(ctx, accountID)
		if err != nil {
			return nil, err
		}
		sites := make([]StaticSite, 0, len(rows))
		for _, r := range rows {
			site := StaticSite{Domain: r.Domain, Folders: []string{models.SiteFolder(r.HomeDir, r.DocumentRoot)}}
			if r.PreviousDocumentRoot != nil {
				site.Folders = append(site.Folders, models.SiteFolder(r.HomeDir, *r.PreviousDocumentRoot))
			}
			sites = append(sites, site)
		}
		return sites, nil
	}
}

// leaveOutStaticSites takes the document roots of the account's static sites
// out of req, and returns them as problems for the report. It is asked right
// before the node starts, as an archive can take hours to get there.
func leaveOutStaticSites(ctx context.Context, read StaticSiteReader, req *agentv1.ApplyDataRequest, plan *MigrationPlan) (*TransferOutcome, error) {
	if read == nil {
		return &TransferOutcome{}, nil
	}
	accountID, err := uuid.Parse(req.GetTenantId())
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: destination account %q: %w", req.GetTenantId(), err)
	}
	sites, err := read(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: look for static sites: %w", err)
	}
	return refuseStaticSites(req, plan, sites), nil
}

// refuseStaticSites leaves out of req every document root that the plan
// gives to a domain of sites, or whose copy would write into its folders.
// The node serves such a domain from its versions, so the files would not
// show, and would mix with what the customer put there.
func refuseStaticSites(req *agentv1.ApplyDataRequest, plan *MigrationPlan, sites []StaticSite) *TransferOutcome {
	outcome := &TransferOutcome{}
	kept := req.Docroots[:0]
	for _, docroot := range req.Docroots {
		domain := staticSiteAt(docroot.GetDestRel(), plan, sites)
		if domain == "" {
			kept = append(kept, docroot)
			continue
		}
		detail := "static hosting is on for " + domain + "; turn it off before its files are imported"
		outcome.Actions = append(outcome.Actions, Action{Kind: "docroot", Name: docroot.GetDestRel(), Status: "error", Detail: detail})
		outcome.Problems = append(outcome.Problems, fmt.Sprintf("document root %s was not imported: %s", docroot.GetDestRel(), detail))
		outcome.HasProblems = true
	}
	req.Docroots = kept
	return outcome
}

// staticSiteAt names the static site that a copy into root would touch.
func staticSiteAt(root string, plan *MigrationPlan, sites []StaticSite) string {
	for _, site := range sites {
		versions := "sites/" + strings.ToLower(site.Domain)
		if within(root, versions) || within(versions, root) {
			return site.Domain
		}
		for _, folder := range site.Folders {
			// A folder inside the site's own may belong to another domain.
			if within(folder, root) {
				return site.Domain
			}
		}
		for _, d := range plan.Domains {
			if domainKey(d.Name) == domainKey(site.Domain) && planRoot(d) == root {
				return site.Domain
			}
		}
	}
	return ""
}

// within reports whether folder is parent or lies in it.
func within(folder, parent string) bool {
	return folder == parent || strings.HasPrefix(folder, parent+"/")
}

// planRoot is the folder the plan gives to d, or "" when it is not a safe one.
func planRoot(d DomainEntry) string {
	root := strings.TrimSpace(d.DocumentRoot)
	if root == "" {
		// Match the importer's default, so missing userdata never drops a site.
		root = "public_html"
	}
	root, ok := cleanTransferRelPath(root)
	if !ok {
		return ""
	}
	return root
}

// prepend puts what the panel refused before what the node reported.
func (o *TransferOutcome) prepend(refused *TransferOutcome) {
	o.Actions = append(refused.Actions, o.Actions...)
	o.Problems = append(refused.Problems, o.Problems...)
	o.HasProblems = o.HasProblems || refused.HasProblems
}
