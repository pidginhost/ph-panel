package staticsite

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

type routingClient struct {
	agentv1.SiteServiceClient
	calls, singles int
	id             string
	code           codes.Code
}

func (c *routingClient) ListSiteRouting(_ context.Context, r *agentv1.ListSiteRoutingRequest, _ ...grpc.CallOption) (*agentv1.ListSiteRoutingResponse, error) {
	c.calls++
	if c.code != codes.OK {
		return nil, status.Error(c.code, "batch")
	}
	if r.GetTenantId() != "tenant" || len(r.GetDomains()) > 1000 {
		return nil, status.Error(codes.InvalidArgument, "scope")
	}
	resp := &agentv1.ListSiteRoutingResponse{}
	for _, d := range r.GetDomains() {
		id := c.id
		if d == "site0.test" {
			id = "stale"
		}
		resp.Sites = append(resp.Sites, &agentv1.SiteRouting{Domain: d, ReleaseId: id, SpaSource: "file"})
	}
	return resp, nil
}
func (c *routingClient) GetSite(context.Context, *agentv1.GetSiteRequest, ...grpc.CallOption) (*agentv1.GetSiteResponse, error) {
	c.singles++
	return &agentv1.GetSiteResponse{Live: &agentv1.SiteRelease{Id: c.id}, Settings: &agentv1.SiteSettings{SpaSource: "auto"}}, nil
}
func TestRoutingBatch(t *testing.T) {
	id := uuid.New()
	rows := make([]Summary, 1002)
	for i := range rows {
		rows[i] = Summary{Domain: fmt.Sprintf("site%d.test", i), Live: &id}
	}
	rows[1001].Live = nil
	c := &routingClient{id: id.String()}
	require.NoError(t, readRouting(t.Context(), c, "tenant", rows[:1000]))
	require.Equal(t, 1, c.calls)
	require.Zero(t, c.singles)
	require.Empty(t, rows[0].SPASource)
	require.Equal(t, "file", rows[999].SPASource)
	require.NoError(t, readRouting(t.Context(), c, "tenant", rows))
	require.Equal(t, 3, c.calls)
	require.Equal(t, "file", rows[1000].SPASource)
	require.Empty(t, rows[1001].SPASource)
	c.code = codes.Unavailable
	require.Error(t, readRouting(t.Context(), c, "tenant", rows[:2]))
	require.Zero(t, c.singles)
	c.code = codes.Unimplemented
	require.NoError(t, readRouting(t.Context(), c, "tenant", rows[:2]))
	require.Equal(t, 2, c.singles)
	require.Equal(t, "auto", rows[0].SPASource)
}
