package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AlertReader is the narrow interface the Notifier reads from.
type AlertReader interface {
	ListPendingNotify(ctx context.Context, reNotifyAfter time.Duration, now time.Time) ([]models.Alert, error)
	MarkNotified(ctx context.Context, id uuid.UUID, now time.Time) error
}

// DeliveryRecorder is the narrow interface the Notifier writes through.
type DeliveryRecorder interface {
	Insert(ctx context.Context, d *models.AlertDelivery) error
}

// ChannelLister returns the currently-enabled channels. Re-evaluated on
// every Drain so operator changes take effect on the next tick without
// a cache invalidation step.
type ChannelLister func(ctx context.Context) ([]Channel, error)

// NotifierDeps bundles the Notifier's injection points.
type NotifierDeps struct {
	Alerts        AlertReader
	Channels      ChannelLister
	Deliveries    DeliveryRecorder
	ReNotifyAfter time.Duration
	PublicURL     string // optional, populates payload.panel_url
	Logger        *slog.Logger
}

// Notifier delivers due alerts via configured Channels. Drain is called
// once per evaluator tick — it picks rows from ListPendingNotify, builds
// a payload, dispatches to each enabled channel that passes the
// severity filter, and records every attempt in alert_deliveries.
type Notifier struct {
	deps NotifierDeps
}

func NewNotifier(deps NotifierDeps) (*Notifier, error) {
	if deps.Alerts == nil {
		return nil, errors.New("alerts: AlertReader required")
	}
	if deps.Channels == nil {
		return nil, errors.New("alerts: Channels required")
	}
	if deps.Deliveries == nil {
		return nil, errors.New("alerts: Deliveries required")
	}
	if deps.ReNotifyAfter <= 0 {
		return nil, fmt.Errorf("alerts: ReNotifyAfter must be positive, got %s", deps.ReNotifyAfter)
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &Notifier{deps: deps}, nil
}

// Drain dispatches all currently-due alerts. Returns the first error
// encountered when listing (terminal — no rows can be processed); per-
// alert and per-channel errors are logged but do not abort the loop.
func (n *Notifier) Drain(ctx context.Context, now time.Time) error {
	pending, err := n.deps.Alerts.ListPendingNotify(ctx, n.deps.ReNotifyAfter, now)
	if err != nil {
		return fmt.Errorf("list pending notifications: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}

	channels, err := n.deps.Channels(ctx)
	if err != nil {
		return fmt.Errorf("list channels: %w", err)
	}
	if len(channels) == 0 {
		// No enabled channels — every pending alert is processed
		// trivially: there is nothing to deliver, so there is nothing
		// to fail. We do NOT bump last_notified_at, otherwise the
		// alert would be marked "delivered" without any actual delivery.
		n.deps.Logger.Debug("notifier drained with no channels configured", "pending", len(pending))
		return nil
	}

	for _, alert := range pending {
		if err := n.deliver(ctx, &alert, channels, now); err != nil {
			n.deps.Logger.Error("deliver alert failed",
				"alert_id", alert.ID, "rule", alert.Rule, "error", err)
		}
	}
	return nil
}

// deliver dispatches one alert to every channel that passes the
// severity filter. Channels are independent: one failure does not block
// the others. last_notified_at is bumped only when every applicable
// channel succeeds; partial failures cause the next tick to retry.
func (n *Notifier) deliver(ctx context.Context, alert *models.Alert, channels []Channel, now time.Time) error {
	state := alert.State()
	payload, err := BuildPayload(alert, state, n.deps.PublicURL)
	if err != nil {
		return fmt.Errorf("build payload: %w", err)
	}

	applicable := 0
	successes := 0
	for _, ch := range channels {
		if !severityPasses(alert.Severity, ch.MinSeverity()) {
			continue
		}
		applicable++

		result := ch.Deliver(ctx, payload)
		errStr := ""
		if result.Error != "" {
			errStr = result.Error
		}
		var errPtr *string
		if errStr != "" {
			errPtr = &errStr
		}
		row := &models.AlertDelivery{
			AlertID:    alert.ID,
			ChannelID:  ch.ID(),
			State:      state,
			Status:     result.Status,
			HTTPStatus: result.HTTPStatus,
			Error:      errPtr,
		}
		if err := n.deps.Deliveries.Insert(ctx, row); err != nil {
			n.deps.Logger.Error("record delivery failed",
				"alert_id", alert.ID, "channel_id", ch.ID(), "error", err)
		}
		if result.Status == "sent" {
			successes++
		} else {
			n.deps.Logger.Warn("delivery failed",
				"alert_id", alert.ID, "channel_id", ch.ID(),
				"http_status", result.HTTPStatus, "error", result.Error)
		}
	}

	if applicable == 0 {
		// No channel wanted this severity. Bump last_notified_at so
		// we don't re-evaluate on every tick — the alert is
		// effectively "delivered to the empty set".
		return n.deps.Alerts.MarkNotified(ctx, alert.ID, now)
	}
	if successes == applicable {
		return n.deps.Alerts.MarkNotified(ctx, alert.ID, now)
	}
	// Partial failure: leave last_notified_at as-is so the next tick
	// retries the failed channels. Successful deliveries on this tick
	// are still recorded in alert_deliveries for audit, so the operator
	// can see "sent on tick T, failed on tick T+1" if a channel
	// degrades.
	return nil
}

// severityPasses reports whether an alert at `alertSev` should reach a
// channel whose min_severity is `chanMin`. error >= warn so "warn" min
// admits both warn and error; "error" min admits only error.
func severityPasses(alertSev, chanMin string) bool {
	if chanMin == models.AlertSeverityError {
		return alertSev == models.AlertSeverityError
	}
	// warn or empty -> admit warn + error
	return alertSev == models.AlertSeverityWarn || alertSev == models.AlertSeverityError
}
