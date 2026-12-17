package admin

import (
	"context"
	"net/http"
	"net/netip"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type moveDNSResult struct {
	Names      []string `json:"names"`
	Unresolved []string `json:"unresolved"`
}

// MoveDNS checks external DNS before a static tenant changes nodes.
// The list is advisory. Neither a timeout nor a move writes DNS records.
func (h *Handler) MoveDNS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, 400, "invalid_account_id")
		return
	}
	acct, err := h.accounts.FindByID(ctx, id)
	if err != nil {
		httputil.RespondError(w, 500, "account_lookup_failed")
		return
	}
	if acct == nil {
		httputil.RespondError(w, 404, "account_not_found")
		return
	}
	if acct.Kind != models.KindStatic || acct.NodeID == nil {
		httputil.RespondError(w, 409, "node_kind_mismatch")
		return
	}
	node, err := h.nodes.FindByID(ctx, *acct.NodeID)
	if err != nil || node == nil {
		httputil.RespondError(w, 500, "node_lookup_failed")
		return
	}
	domains, err := h.domains.ListByAccount(ctx, id)
	if err != nil {
		httputil.RespondError(w, 500, "domain_lookup_failed")
		return
	}
	names := make([]string, len(domains))
	for i := range domains {
		names[i] = domains[i].Name
	}
	httputil.RespondJSON(w, 200, namesAtOldNode(ctx, h.nsLookup, names, node.IPAddress, node.IPv6Address))
}

func namesAtOldNode(ctx context.Context, lookup nameserverLookup, names []string, addresses ...string) moveDNSResult {
	ctx, cancel := context.WithTimeout(ctx, nameserverLookupTimeout)
	defer cancel()
	old := map[netip.Addr]bool{}
	for _, ip := range addresses {
		if addr, err := netip.ParseAddr(ip); err == nil {
			old[addr.Unmap()] = true
		}
	}
	matches, failed := make([]bool, len(names)), make([]bool, len(names))
	var wg sync.WaitGroup
	// Use one deadline for the entire check and bound resolver concurrency.
	workers := min(6, len(names))
	for w := range workers {
		wg.Go(func() {
			for i := w; i < len(names); i += workers {
				if ctx.Err() != nil {
					failed[i] = true
					continue
				}
				ips, err := lookup(ctx, names[i])
				failed[i] = err != nil || len(ips) == 0
				for _, ip := range ips {
					if old[ip.Unmap()] {
						matches[i] = true
						break
					}
				}
			}
		})
	}
	wg.Wait()
	result := moveDNSResult{Names: []string{}, Unresolved: []string{}}
	for i, name := range names {
		if matches[i] {
			result.Names = append(result.Names, name)
		} else if failed[i] {
			result.Unresolved = append(result.Unresolved, name)
		}
	}
	return result
}
