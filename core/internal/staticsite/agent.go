// Package staticsite holds the panel's rules for static sites.
package staticsite

import (
	"context"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// SiteDialer opens the SiteService of the agent on nodeID. The caller owns
// the connection and must call the returned close function when done.
// ApplyChangePusher.SitesClient is the production dialer.
type SiteDialer func(ctx context.Context, nodeID uuid.UUID) (agentv1.SiteServiceClient, func() error, error)
