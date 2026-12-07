package alerts

import (
	"context"
	"fmt"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// CSMFindingReader is the read the csm_finding rule needs. *repo.CSMRepo
// satisfies it.
type CSMFindingReader interface {
	ActiveFindings(ctx context.Context, since time.Time, minSeverity int) ([]models.CSMFindingView, error)
}

const RuleCSMFinding = "csm_finding"

// csmFindingWindow is how long a finding keeps its alert open after CSM
// last reported it. CSM sends a condition it still sees again once its own
// alert for it is 24 hours old, at its next scan, and deep scans run hourly
// by default. A 24-hour window would resolve a still-present finding just
// before that repeat and fire it again just after, every day. 26 hours
// covers the re-send, one scan and an hour of webhook delivery delay, so a
// live finding stays firing and one CSM stops reporting resolves a little
// over a day after its last report.
const csmFindingWindow = 26 * time.Hour

// csmMinAlertSeverity is CSM's "high". Warnings stay in the findings list
// and never page anyone.
const csmMinAlertSeverity = 1

// CSMFindingRule fires one alert per (node, finding identity) for each
// high or critical CSM finding reported inside csmFindingWindow.
//
// ScopeKey format: "node:<uuid>:csm:<remote_finding_id>"
type CSMFindingRule struct {
	Findings CSMFindingReader
}

func (r *CSMFindingRule) Name() string { return RuleCSMFinding }

func (r *CSMFindingRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	rows, err := r.Findings.ActiveFindings(ctx, now.Add(-csmFindingWindow), csmMinAlertSeverity)
	if err != nil {
		return nil, fmt.Errorf("list active csm findings: %w", err)
	}
	out := make([]Fact, 0, len(rows))
	for _, f := range rows {
		nodeID := f.NodeID
		meta := map[string]any{
			"finding_id":    f.ID.String(),
			"check":         f.Check,
			"csm_severity":  f.Severity,
			"node_id":       f.NodeID.String(),
			"node_hostname": f.NodeHostname,
			"occurrences":   f.Occurrences,
			"last_seen_at":  f.LastSeenAt.UTC().Format(time.RFC3339),
		}
		if f.Attacker != "" {
			meta["attacker"] = f.Attacker
		}
		if f.AccountID != nil {
			meta["account_id"] = f.AccountID.String()
			meta["account_username"] = f.AccountUsername
		}
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + f.NodeID.String() + ":csm:" + f.RemoteFindingID,
			Severity: csmAlertSeverity(f.Severity),
			Message:  fmt.Sprintf("CSM %s on %s: %s", f.Check, f.NodeHostname, f.Message),
			Metadata: meta,
		})
	}
	return out, nil
}

// csmAlertSeverity maps CSM's critical to error and high to warn.
func csmAlertSeverity(sev int) string {
	if sev >= 2 {
		return models.AlertSeverityError
	}
	return models.AlertSeverityWarn
}
