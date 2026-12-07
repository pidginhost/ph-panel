package alerts_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// stubCSMFindings filters like the real query: findings at or above the
// requested severity, last seen at or after since.
type stubCSMFindings struct {
	rows        []models.CSMFindingView
	err         error
	since       time.Time
	minSeverity int
}

func (s *stubCSMFindings) ActiveFindings(_ context.Context, since time.Time, minSeverity int) ([]models.CSMFindingView, error) {
	s.since, s.minSeverity = since, minSeverity
	if s.err != nil {
		return nil, s.err
	}
	var out []models.CSMFindingView
	for _, r := range s.rows {
		if r.Severity >= minSeverity && !r.LastSeenAt.Before(since) {
			out = append(out, r)
		}
	}
	return out, nil
}

func csmFinding(nodeID uuid.UUID, remoteID string, severity int, lastSeen time.Time) models.CSMFindingView {
	return models.CSMFindingView{
		CSMFinding: models.CSMFinding{
			ID: uuid.New(), NodeID: nodeID, RemoteFindingID: remoteID, Check: "ssh_bruteforce",
			Severity: severity, Message: "brute force", Attacker: "203.0.113.7", LastSeenAt: lastSeen,
			Occurrences: 3,
		},
		NodeHostname: "node1.example.com",
	}
}

func TestCSMFindingRuleFiresOnHighAndCritical(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	nodeID := uuid.New()
	accountID := uuid.New()
	critical := csmFinding(nodeID, "crit", 2, now.Add(-time.Hour))
	critical.AccountID = &accountID
	critical.AccountUsername = "alice"
	stub := &stubCSMFindings{rows: []models.CSMFindingView{
		critical,
		csmFinding(nodeID, "high", 1, now.Add(-2*time.Hour)),
		csmFinding(nodeID, "warning", 0, now.Add(-time.Hour)),
		csmFinding(nodeID, "quiet", 2, now.Add(-48*time.Hour)),
	}}

	facts, err := (&alerts.CSMFindingRule{Findings: stub}).Evaluate(context.Background(), now)
	require.NoError(t, err)

	assert.Equal(t, 1, stub.minSeverity, "warnings never alert")
	assert.Equal(t, now.Add(-26*time.Hour), stub.since)
	require.Len(t, facts, 2)
	byScope := map[string]alerts.Fact{}
	for _, f := range facts {
		byScope[f.ScopeKey] = f
	}
	crit, ok := byScope["node:"+nodeID.String()+":csm:crit"]
	require.True(t, ok, "scope is per node and finding identity: %v", byScope)
	assert.Equal(t, models.AlertSeverityError, crit.Severity)
	assert.Equal(t, &nodeID, crit.NodeID)
	assert.Contains(t, crit.Message, "ssh_bruteforce")
	assert.Contains(t, crit.Message, "node1.example.com")
	assert.Equal(t, "ssh_bruteforce", crit.Metadata["check"])
	assert.Equal(t, 2, crit.Metadata["csm_severity"])
	assert.Equal(t, "node1.example.com", crit.Metadata["node_hostname"])
	assert.Equal(t, "203.0.113.7", crit.Metadata["attacker"])
	assert.Equal(t, accountID.String(), crit.Metadata["account_id"])
	assert.Equal(t, "alice", crit.Metadata["account_username"])

	high, ok := byScope["node:"+nodeID.String()+":csm:high"]
	require.True(t, ok)
	assert.Equal(t, models.AlertSeverityWarn, high.Severity)
	assert.NotContains(t, high.Metadata, "account_id", "no account, no account metadata")
}

// A finding CSM stops reporting drops out of the window, and the evaluator
// resolves its alert like any other fact that went away.
func TestCSMFindingRuleResolvesAfterTheWindow(t *testing.T) {
	start := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	nodeID := uuid.New()
	stub := &stubCSMFindings{rows: []models.CSMFindingView{csmFinding(nodeID, "crit", 2, start)}}
	writer := &fakeAlertWriter{}
	now := start
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules:    []alerts.Rule{&alerts.CSMFindingRule{Findings: stub}},
		Alerts:   writer,
		Interval: time.Minute,
		NowFn:    func() time.Time { return now },
	})
	require.NoError(t, err)

	require.NoError(t, ev.Tick(context.Background()))
	require.Len(t, writer.upserts, 1)
	require.Len(t, writer.resolves, 1)
	assert.Equal(t, alerts.RuleCSMFinding, writer.resolves[0].rule)
	assert.Equal(t, []string{"node:" + nodeID.String() + ":csm:crit"}, writer.resolves[0].keep)

	now = start.Add(25 * time.Hour)
	require.NoError(t, ev.Tick(context.Background()))
	assert.Len(t, writer.upserts, 2, "still inside the window")

	now = start.Add(26*time.Hour + time.Minute)
	require.NoError(t, ev.Tick(context.Background()))
	assert.Len(t, writer.upserts, 2, "quiet past the window")
	require.Len(t, writer.resolves, 3)
	assert.Empty(t, writer.resolves[2].keep, "nothing kept, so the open alert resolves")
}

func TestCSMFindingRulePropagatesQueryError(t *testing.T) {
	_, err := (&alerts.CSMFindingRule{Findings: &stubCSMFindings{err: errors.New("db down")}}).
		Evaluate(context.Background(), time.Now())
	require.Error(t, err)
}
