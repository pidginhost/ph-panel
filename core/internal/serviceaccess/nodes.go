package serviceaccess

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type Destination struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
	Former    []string `json:"former_addresses"`
}

func (s *Accounts) Nodes(ctx context.Context, c *models.ServiceClient) ([]Destination, error) {
	ids, _, err := Allocation(ctx, s.DB, c)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `WITH current_nodes AS (
 SELECT id,hostname,ip_address,ipv6_address FROM nodes WHERE node_type='static' AND status='active' AND revoked_at IS NULL
 )
 SELECT id,hostname,addr,false FROM current_nodes, LATERAL unnest(ARRAY[ip_address,ipv6_address]) addr WHERE addr<>''
 UNION ALL SELECT h.node_id,COALESCE(n.hostname,h.hostname),h.address,true
 FROM service_node_addresses h LEFT JOIN current_nodes n ON n.id=h.node_id
 WHERE h.last_seen>now()-interval '365 days'
 AND NOT EXISTS (SELECT 1 FROM current_nodes x WHERE x.id=h.node_id AND h.address IN(x.ip_address,x.ipv6_address))
 ORDER BY 2,1,4,3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	out := []Destination{}
	var last uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		var host, addr string
		var former bool
		if err := rows.Scan(&id, &host, &addr, &former); err != nil {
			return nil, err
		}
		if len(ids) > 0 && !slices.Contains(ids, id) {
			continue
		}
		ip, err := netip.ParseAddr(addr)
		if err != nil || ip.Zone() != "" {
			slog.WarnContext(ctx, "ignoring invalid static node address", "node", id)
			continue
		}
		if last != id || len(out) == 0 {
			out = append(out, Destination{Name: host, Addresses: []string{}, Former: []string{}})
			last = id
		}
		d := &out[len(out)-1]
		if former {
			d.Former = append(d.Former, ip.String())
		} else {
			d.Addresses = append(d.Addresses, ip.String())
		}
	}
	return out, rows.Err()
}
