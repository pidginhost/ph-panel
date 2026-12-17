package staticsite

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// NewServiceFromPusher builds the service on the pusher's connections to the
// nodes. A nil pusher reads as nodes that do not answer.
func NewServiceFromPusher(db *sql.DB, events *service.EventDispatcher, limits *service.LimitChecker, pusher *service.ApplyChangePusher, staleAfter time.Duration) *Service {
	if pusher == nil {
		return NewService(db, events, limits, nil, nil, staleAfter)
	}
	files := func(ctx context.Context, nodeID uuid.UUID) (agentv1.FileServiceClient, func() error, error) {
		client, err := pusher.FilesClient(ctx, nodeID)
		if err != nil {
			return nil, nil, err
		}
		return client.Files(), client.Close, nil
	}
	return NewService(db, events, limits, pusher.SitesClient, files, staleAfter)
}
