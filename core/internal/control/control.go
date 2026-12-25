// Package control implements the server side of panel.v1.ControlService.
// This is the endpoint agents dial to report liveness (Heartbeat) and
// runtime events (ReportEvents). The package is thin: each handler
// validates, delegates to a repo, and translates repo errors into the
// right gRPC status codes. Business logic that spans both tables
// (orphan reconciliation, admin aggregations) lives in dedicated
// services that read from the same repos — this file only handles
// the agent-facing surface.
package control

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Upper bound on events in a single ReportEvents batch. The agent's
// default is 50; anything dramatically over that is either a buggy
// client or an attempt to exhaust memory. Rejecting oversize batches
// cleanly at the edge is cheaper than chasing the symptoms downstream.
const maxEventsPerBatch = 500

// NodeHealthRepo is the subset of repo.NodeHealthRepo the service
// needs. Declaring it as an interface here keeps control/ free of a
// direct dependency on database/sql and makes unit testing trivial if
// we ever want that — today, integration tests against a real DB are
// the coverage.
type NodeHealthRepo interface {
	Upsert(ctx context.Context, h *models.NodeHealth) error
	RecordHeartbeat(ctx context.Context, h *models.NodeHealth, staleAfter time.Duration, since time.Time) (bool, error)
}

// NodeEventRepo is the narrow interface used for event ingest.
type NodeEventRepo interface {
	Insert(ctx context.Context, e *models.NodeEvent) (bool, error)
}

// Side-effect writers. Every event in a ReportEvents batch comes from
// one node, bound to the caller's mTLS leaf by
// NodeIdentityUnaryInterceptor, but the tenant, domain and mailbox the
// event names are the agent's own claims. Each writer therefore first
// places the named resource against the reporting node and takes that
// node on every write, so a compromised agent can only move figures for
// resources homed on its own node.

// SSLStatusWriter is the subset of repo.DomainRepo the
// cert_renewed handler needs. Persisting cert metadata reported
// by the agent (expires_at + issuer + fingerprint) gives admins
// + tenants inline visibility into cert status without having to
// ssh into a node. Optional — deployments without account state
// (HTTP-only mode) skip the side-effect.
type SSLStatusWriter interface {
	DomainHome(ctx context.Context, nodeID uuid.UUID, domainName string) (models.ResourceHome, error)
	UpdateSSLStatus(ctx context.Context, nodeID uuid.UUID, domainName string, expiresAt time.Time, issuer, fingerprint string) error
}

// MailboxUsageWriter is the subset of repo.EmailAccountRepo the
// mailbox_usage handler needs. The agent's MailboxReporter runs
// `doveadm quota get -A` periodically and emits one event per
// mailbox; the panel rolls the figure into
// `email_accounts.used_mb`.
type MailboxUsageWriter interface {
	MailboxHome(ctx context.Context, nodeID uuid.UUID, address string) (models.ResourceHome, error)
	UpdateUsageOnNode(ctx context.Context, nodeID uuid.UUID, address string, usedMB int) error
}

// AccountUsageWriter is the subset of repo.AccountRepo the
// tenant_usage handler needs. Defining the interface here lets tests
// substitute a fake without pulling the full repo surface, and lets
// the handler stay a no-op when no writer is wired (HTTP-only
// deployments without account state).
//
// One event from the agent can carry any subset of the supported
// fields — disk-only, bandwidth-only, cpu+procs, error-count, or
// any combination. The handler calls each method independently so
// a missing or malformed field doesn't suppress the others. The
// runtime-usage method takes "-1" sentinels (negative cpu_pct,
// negative proc count) to mean "leave column unchanged"; this
// keeps the disk + bandwidth + cpu + error collectors independent
// without overwriting one another's recent values.
type AccountUsageWriter interface {
	AccountHome(ctx context.Context, nodeID, accountID uuid.UUID) (models.ResourceHome, error)
	UpdateDiskUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error
	UpdateBandwidthUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error
	UpdateRedisUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error
	UpdateRuntimeUsage(ctx context.Context, nodeID, accountID uuid.UUID, cpuPct float64, procs int, errorCount int) error
	UpdateMemoryUsage(ctx context.Context, nodeID, accountID uuid.UUID, usedMB, limitMB int64) error
}

// NodeRenewRepo is the narrow interface the RenewCert handler needs.
// FindByID lets the handler enforce "node must exist + must not be
// revoked + must still trust the presented leaf" without pulling in the
// full NodeRepo API. UpdateAgentCert persists the renewal.
type NodeRenewRepo interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.Node, error)
	UpdateAgentCert(ctx context.Context, id uuid.UUID, rot models.AgentCertRotation) error
}

// CASigner is the narrow subset of *ca.Manager the RenewCert handler
// uses. Interface-typed so the service does not hard-depend on the CA
// package; swapping in a stub for unit tests stays trivial.
type CASigner interface {
	SignCSR(csrDER []byte, opts ca.SignOpts) ([]byte, error)
}

// MinRenewalInterval caps how often a single node may renew. An
// agent that reaches this handler more frequently is either buggy or
// compromised; either way the right answer is ResourceExhausted,
// which is retryable but communicates the rate limit. 24h is more
// than generous: a healthy agent renews once every ~335 days
// (1y - 30d threshold).
const MinRenewalInterval = 24 * time.Hour

// PreviousLeafOverlap is how long the leaf that authenticated a renewal
// keeps working after it. The agent holds that leaf until it has stored
// and loaded the renewed one; when the response is lost or the new pair
// fails to load it stays on the old leaf and retries on a later check,
// which MinRenewalInterval holds back for a day and the agent's
// six-hour check cadence can delay further. Three rate-limit windows
// leave room for two such retries. Anyone else holding a copy of the
// old leaf loses it when the window closes, or at once on
// re-bootstrap. Retrying with the previous leaf does not restart its
// overlap window.
const PreviousLeafOverlap = 3 * MinRenewalInterval

// Service is the ControlService server. It is registered on the panel's
// gRPC server in main.go; it holds no request-scoped state and is safe
// for concurrent use (the repos handle serialisation at the DB layer).
type Service struct {
	panelv1.UnimplementedControlServiceServer

	health  NodeHealthRepo
	events  NodeEventRepo
	nodes   NodeRenewRepo      // optional — required only for RenewCert
	ca      CASigner           // optional — required only for RenewCert
	usage   AccountUsageWriter // optional — drives tenant_usage event handling
	domains SSLStatusWriter    // optional — drives cert_renewed event handling
	mailbox MailboxUsageWriter // optional — drives mailbox_usage event handling
	metrics NodeMetricWriter   // optional — destination for periodic host samples
	dns     DNSIdentityWriter  // optional — stores the DNS cluster identity of each beat
	// staleAfter, when set, makes each beat report whether it recovers
	// its node; onRecovered (optional) is told about every recovery seen
	// since startedAt.
	staleAfter  time.Duration
	startedAt   time.Time
	onRecovered func(nodeID uuid.UUID)
	logger      *slog.Logger
	now         func() time.Time
}

// NodeMetricWriter stores the periodic host samples the agent reports
// on the event channel (mail queue depth, rspamd counters, per-message
// queue state). They are telemetry, not events, and a single node
// produced enough of them to drown the admin events feed.
type NodeMetricWriter interface {
	Insert(ctx context.Context, m *models.NodeMetric) (bool, error)
}

// DNSIdentityWriter is the subset of repo.NodeDNSIdentityRepo the
// heartbeat needs. id is nil when the agent sent no DNS identity.
type DNSIdentityWriter interface {
	ReplaceFromHeartbeat(ctx context.Context, nodeID uuid.UUID, id *panelv1.DNSClusterIdentity) (bool, error)
}

// NewService builds a Service. health and events are required; a nil
// logger falls back to slog.Default so the server never panics on a
// config oversight. nodes + signer are optional: if either is nil the
// RenewCert RPC returns Unimplemented, which matches the "HTTP-only
// mode, no CA configured" deployment shape.
func NewService(health NodeHealthRepo, events NodeEventRepo, nodes NodeRenewRepo, signer CASigner, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		health: health, events: events,
		nodes: nodes, ca: signer,
		logger: logger, now: time.Now,
	}
}

// WithUsageWriter wires the account-usage repo. tenant_usage samples
// are side-effect only, so production must wire this writer before it
// accepts agent traffic. Wired from main.go after the AccountRepo is
// built.
func (s *Service) WithUsageWriter(w AccountUsageWriter) *Service {
	s.usage = w
	return s
}

// WithMetricWriter wires the node_metrics repo. Without it the periodic
// samples fall back to node_events, which is the pre-split behaviour:
// noisy, but never silently dropped. Production main.go always wires it.
func (s *Service) WithMetricWriter(w NodeMetricWriter) *Service {
	s.metrics = w
	return s
}

// WithDNSIdentityWriter wires the DNS identity store. Every beat
// replaces the node's stored identity, so a node that stops reporting
// one keeps no earlier readiness. Production main.go always wires it.
func (s *Service) WithDNSIdentityWriter(w DNSIdentityWriter) *Service {
	s.dns = w
	return s
}

// WithRecovery makes a heartbeat that ends a gap, after no beat within
// staleAfter or from a restarted agent, wake the node's DNS zone
// publications that wait for it. When the beat before the gap arrived at or
// after startedAt, the panel process start, it also calls onRecovered: an
// older one means the panel was down, not the agent. onRecovered may be nil
// and must not block: it runs on the heartbeat request path.
func (s *Service) WithRecovery(staleAfter time.Duration, startedAt time.Time, onRecovered func(nodeID uuid.UUID)) *Service {
	s.staleAfter, s.startedAt, s.onRecovered = staleAfter, startedAt, onRecovered
	return s
}

// WithSSLStatusWriter wires the domain repo so cert_renewed events
// roll forward `domains.ssl_expires_at / ssl_issuer / ssl_fingerprint`.
// Without it the events still land in node_events but the inline
// cert-status column on the SPA stays stale.
func (s *Service) WithSSLStatusWriter(w SSLStatusWriter) *Service {
	s.domains = w
	return s
}

// WithMailboxUsageWriter wires the email-account repo so
// mailbox_usage events roll forward `email_accounts.used_mb`.
// mailbox_usage samples are side-effect only, so production must wire
// this writer before it accepts agent traffic.
func (s *Service) WithMailboxUsageWriter(w MailboxUsageWriter) *Service {
	s.mailbox = w
	return s
}

// Heartbeat validates the agent's identity claim, upserts the latest
// health snapshot, and returns the panel's wall clock so agents can
// detect significant clock drift.
func (s *Service) Heartbeat(ctx context.Context, req *panelv1.HeartbeatRequest) (*panelv1.HeartbeatResponse, error) {
	nodeID, err := parseNodeID(req.GetNodeId())
	if err != nil {
		return nil, err
	}

	snapshot := &models.NodeHealth{
		NodeID:        nodeID,
		AgentVersion:  req.GetAgentVersion(),
		BuildHash:     req.GetBuildHash(),
		UptimeSeconds: req.GetUptimeSeconds(),
		TenantCount:   req.GetTenantCount(),
		// Host state, refreshed every beat: a node that gains or loses a
		// capability converges without either side restarting. An agent
		// too old to send the field reports nothing, which stores as "no
		// optional features" — never as "unknown".
		Capabilities: sanitizeCapabilities(req.GetCapabilities()),
	}
	snapshot.AgentSentAt = agentTimestamp(req.SentAt)
	if req.SentAt != nil && !snapshot.AgentSentAt.Valid {
		s.logger.Warn("ignored invalid heartbeat timestamp", "node_id", nodeID)
	}
	if req.Load != nil {
		snapshot.Storage = storageSnapshot(req.Load.Storage)
		if len(req.Load.Storage) > 0 && snapshot.Storage == nil {
			s.logger.Warn("ignored invalid storage snapshot", "node_id", nodeID)
		}
		snapshot.CPUPct = s.loadPercent(nodeID, "cpu_pct", req.Load.GetCpuPct())
		snapshot.MemPct = s.loadPercent(nodeID, "mem_pct", req.Load.GetMemPct())
		snapshot.DiskPct = s.loadPercent(nodeID, "disk_pct", req.Load.GetDiskPct())
		snapshot.CPUCount = sql.NullInt32{Int32: req.Load.GetCpuCount(), Valid: true}
		snapshot.MemTotalBytes = sql.NullInt64{Int64: int64(req.Load.GetMemTotalBytes()), Valid: true}   // #nosec G115 -- bounded by host RAM (uint64 → int64)
		snapshot.DiskTotalBytes = sql.NullInt64{Int64: int64(req.Load.GetDiskTotalBytes()), Valid: true} // #nosec G115 -- bounded by disk size (uint64 → int64)
	}

	recovered := false
	if s.staleAfter > 0 {
		recovered, err = s.health.RecordHeartbeat(ctx, snapshot, s.staleAfter, s.startedAt)
	} else {
		err = s.health.Upsert(ctx, snapshot)
	}
	if err != nil {
		if isFKViolation(err) {
			return nil, status.Errorf(codes.NotFound, "unknown node %s", nodeID)
		}
		s.logger.Error("heartbeat upsert failed", "node_id", nodeID, "error", err)
		return nil, status.Errorf(codes.Internal, "persist heartbeat: %v", err)
	}
	if recovered {
		s.logger.Info("node agent is back", "node_id", nodeID)
		if s.onRecovered != nil {
			s.onRecovered(nodeID)
		}
	}
	// DNS identity never decides liveness. A failed write leaves the
	// stored report to age out, which the cluster treats as not ready.
	if s.dns != nil {
		if _, err := s.dns.ReplaceFromHeartbeat(ctx, nodeID, req.GetDnsCluster()); err != nil {
			s.logger.Error("dns identity update failed", "node_id", nodeID, "error", err)
		}
	}

	return &panelv1.HeartbeatResponse{ServerTime: timestamppb.New(s.now())}, nil
}

// PostgreSQL rounds to microseconds. Truncate first so the last valid
// protobuf instant cannot round up to year 10000 and break JSON output.
func agentTimestamp(ts *timestamppb.Timestamp) sql.NullTime {
	if !ts.IsValid() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: ts.AsTime().Truncate(time.Microsecond), Valid: true}
}

// loadPercent prepares one heartbeat percentage for storage. The proto
// defines them as [0.0, 100.0]; anything else is a sampler bug in the agent
// and is logged. A finite outlier is stored as-is so dashboards can flag it.
// NaN and infinities become unknown: JSON cannot encode them, so one stored
// value would empty every response that includes the node.
func (s *Service) loadPercent(nodeID uuid.UUID, name string, pct float64) sql.NullFloat64 {
	if !(pct >= 0 && pct <= 100) {
		s.logger.Warn("out-of-range percentage in heartbeat", "node_id", nodeID, "field", name, "value", pct)
	}
	return sql.NullFloat64{Float64: pct, Valid: !math.IsNaN(pct) && !math.IsInf(pct, 0)}
}

// ReportEvents ingests a batch of runtime events. Durable events and
// metrics use the agent's event_id as their dedup key; side-effect-only
// and deliberately filtered events are handled without a row. Every
// successfully handled event is added to accepted_event_ids so the
// agent removes it from its outbox.
//
// Malformed individual events are skipped with a log line rather than
// failing the whole batch. A bad event should not cost the agent the
// chance to deliver its other 49.
//
// req.node_id is the reporting node: NodeIdentityUnaryInterceptor has
// already bound it to the caller's mTLS leaf. Every side effect is
// scoped to that node, so an event naming a tenant, domain or mailbox
// homed elsewhere is acknowledged and dropped.
func (s *Service) ReportEvents(ctx context.Context, req *panelv1.ReportEventsRequest) (*panelv1.ReportEventsResponse, error) {
	nodeID, err := parseNodeID(req.GetNodeId())
	if err != nil {
		return nil, err
	}
	if len(req.GetEvents()) > maxEventsPerBatch {
		return nil, status.Errorf(codes.InvalidArgument,
			"batch too large: %d events (max %d)", len(req.Events), maxEventsPerBatch)
	}

	accepted := make([]string, 0, len(req.GetEvents()))
	var sawFKViolation bool

	for _, ev := range req.GetEvents() {
		if ev.GetEventId() == "" || ev.GetEventType() == "" {
			s.logger.Warn("skipping malformed event",
				"node_id", nodeID,
				"event_id", ev.GetEventId(),
				"event_type", ev.GetEventType(),
			)
			continue
		}

		// Clean text for storage only. Removing bytes from identifiers or
		// numbers can turn malformed usage into a valid update.
		rawMetadata := ev.GetMetadata()
		ev = storageEvent(ev)

		occurredAt := s.now()
		if ts := agentTimestamp(ev.OccurredAt); ts.Valid {
			occurredAt = ts.Time
		} else if ev.OccurredAt != nil {
			s.logger.Warn("ignored invalid event timestamp", "node_id", nodeID, "event_id", ev.EventId)
		}

		// Periodic host samples go to node_metrics instead: they are
		// telemetry, and at ~120 rows an hour from a single node they
		// buried the operator-relevant events in the admin feed.
		if s.metrics != nil && models.IsMetricEventType(ev.GetEventType()) {
			sample := &models.NodeMetric{
				NodeID:     nodeID,
				EventID:    ev.GetEventId(),
				MetricType: ev.GetEventType(),
				MetricKey:  metricKeyFor(ev),
				SampledAt:  occurredAt,
				Metadata:   encodeMetadata(ev.GetMetadata()),
			}
			if _, err := s.metrics.Insert(ctx, sample); err != nil {
				if isFKViolation(err) {
					sawFKViolation = true
					break
				}
				if unstorableEvent(err, sample.EventID, sample.MetricType, "") {
					s.logger.Warn("metric cannot be stored, dropped",
						"node_id", nodeID, "event_id", ev.GetEventId(), "error", err)
					accepted = append(accepted, ev.GetEventId())
					continue
				}
				s.logger.Warn("metric insert failed, will be retried",
					"node_id", nodeID, "event_id", ev.GetEventId(), "error", err)
				// Current-state reads follow successful insert order. Returning
				// no acknowledgements prevents a later sample from overtaking
				// this one when the agent retries the ordered batch.
				return nil, status.Error(codes.Internal, "persist node telemetry")
			}
			accepted = append(accepted, ev.GetEventId())
			continue
		}

		row := &models.NodeEvent{
			NodeID:       nodeID,
			EventID:      ev.GetEventId(),
			EventType:    ev.GetEventType(),
			Severity:     ev.GetSeverity(),
			ResourceType: ev.GetResourceType(),
			ResourceID:   ev.GetResourceId(),
			Message:      ev.GetMessage(),
			Metadata:     encodeMetadata(ev.GetMetadata()),
			OccurredAt:   occurredAt,
		}

		if keepAsEvent(ev) {
			if _, err := s.events.Insert(ctx, row); err != nil {
				if isFKViolation(err) {
					sawFKViolation = true
					break
				}
				if unstorableEvent(err, row.EventID, row.EventType, row.Severity) {
					s.logger.Warn("event cannot be stored, dropped",
						"node_id", nodeID, "event_id", ev.GetEventId(), "error", err)
					accepted = append(accepted, ev.GetEventId())
					continue
				}
				s.logger.Warn("event insert failed, will be retried",
					"node_id", nodeID, "event_id", ev.GetEventId(), "error", err)
				// Do not ack — agent will retry.
				continue
			}
		}
		// Side-effect for tenant_usage events: roll forward the
		// account's usage fields. These samples have no durable event
		// row, so a failed write must remain unacked for retry.
		if ev.GetEventType() == "tenant_usage" {
			if err := s.applyTenantUsage(ctx, nodeID, rawMetadata); err != nil {
				continue
			}
		}
		// Side-effect for cert_renewed events: roll forward the
		// domain's ssl_expires_at / issuer / fingerprint. Best effort:
		// the event row above is the durable record.
		if ev.GetEventType() == "cert_renewed" {
			s.applyCertRenewed(ctx, nodeID, rawMetadata)
		}
		// Side-effect for mailbox_usage events: roll forward the
		// per-mailbox used_mb column. It follows the same retry rule as
		// tenant usage because it has no durable event row.
		if ev.GetEventType() == "mailbox_usage" {
			if err := s.applyMailboxUsage(ctx, nodeID, rawMetadata); err != nil {
				continue
			}
		}
		// Inserted, already-present, or deliberately not kept: all count
		// as accepted so the agent stops retrying this id.
		accepted = append(accepted, ev.GetEventId())
	}

	if sawFKViolation {
		return nil, status.Errorf(codes.NotFound, "unknown node %s", nodeID)
	}
	return &panelv1.ReportEventsResponse{AcceptedEventIds: accepted}, nil
}

// keepAsEvent decides whether an event earns a durable node_events row.
//
// Two kinds of event do not:
//   - tenant_usage and mailbox_usage, whose figures are applied to
//     accounts / account_runtime_usage / mailboxes above. Those columns
//     are the authoritative record; the event row is a duplicate.
//   - runtime_progress for an intermediate installer step. One
//     operation emits started/step/completed chatter that nothing reads,
//     so only failures and the operation's own outcome are kept.
func keepAsEvent(ev *panelv1.Event) bool {
	switch ev.GetEventType() {
	case "tenant_usage", "mailbox_usage":
		return false
	case "runtime_progress":
		if ev.GetSeverity() != models.EventSeverityInfo {
			return true
		}
		md := ev.GetMetadata()
		status := md["status"]
		return status == "failed" || (status == "completed" && md["step"] == md["operation"])
	}
	return true
}

// metricKeyFor returns the per-object key a metric row is stored under.
// Host-level samples have none; a queued message is keyed by its Postfix
// queue id so the current queue is one row per message, not one row per
// message per sample.
func metricKeyFor(ev *panelv1.Event) string {
	if ev.GetEventType() != models.MetricTypeMailQueueMsg {
		return ""
	}
	if id := ev.GetMetadata()["queue_id"]; id != "" {
		return id
	}
	return ev.GetResourceId()
}

// applyTenantUsage parses tenant_id + the per-resource MB figures
// out of a tenant_usage event's metadata and pushes them to the
// account row. The metadata vocabulary is part of the stable
// agent→panel contract — the agent's usage collectors write
// "tenant_id" plus one of "disk_used_mb" / "bandwidth_used_mb" /
// "redis_used_mb" per event. An event may carry any subset of these
// fields; each is processed independently so a missing or malformed
// figure does not suppress the others.
//
// Only an account homed on nodeID is written. A sample about any other
// account is dropped: the reporting agent does not host it.
func (s *Service) applyTenantUsage(ctx context.Context, nodeID uuid.UUID, md map[string]string) error {
	if s.usage == nil {
		return nil
	}
	tid, valid := parseUsageTenantID(md["tenant_id"])
	if !valid {
		s.logger.Warn("tenant_usage event: bad tenant_id", "node_id", nodeID, "value", md["tenant_id"])
		return nil
	}
	home, err := s.usage.AccountHome(ctx, nodeID, tid)
	if err != nil {
		s.logger.Warn("tenant_usage event: resolve account placement failed",
			"node_id", nodeID, "tenant_id", tid, "error", err)
		return fmt.Errorf("resolve account placement: %w", err)
	}
	if home != models.ResourceOnNode {
		s.dropUnplaced("tenant_usage", nodeID, home, "tenant_id", tid)
		return nil
	}
	var writeErr error
	if v, ok := md["disk_used_mb"]; ok && v != "" {
		mb, err := parseUsageMB(v)
		if err != nil {
			s.logger.Warn("tenant_usage event: bad disk_used_mb", "value", v)
		} else if err := s.usage.UpdateDiskUsed(ctx, nodeID, tid, mb); err != nil {
			s.logger.Warn("tenant_usage event: write disk_used_mb failed",
				"tenant_id", tid, "mb", mb, "error", err)
			writeErr = errors.Join(writeErr, fmt.Errorf("write disk_used_mb: %w", err))
		}
	}
	if _, exact := md["bandwidth_used_bytes"]; exact {
		snapshot, valid := parseTraffic(md)
		if !valid {
			s.logger.Warn("tenant_usage event: invalid traffic snapshot", "tenant_id", tid)
		} else if writer, ok := s.usage.(exactUsageWriter); ok {
			if err := writer.UpdateTraffic(ctx, nodeID, tid, snapshot); err != nil {
				writeErr = errors.Join(writeErr, fmt.Errorf("write traffic: %w", err))
			}
		} else {
			writeErr = errors.Join(writeErr, errors.New("exact traffic writer unavailable"))
		}
	} else if v, ok := md["bandwidth_used_mb"]; ok && v != "" {
		mb, err := parseUsageMB(v)
		if err != nil {
			s.logger.Warn("tenant_usage event: bad bandwidth_used_mb", "value", v)
		} else if err := s.usage.UpdateBandwidthUsed(ctx, nodeID, tid, mb); err != nil {
			s.logger.Warn("tenant_usage event: write bandwidth_used_mb failed",
				"tenant_id", tid, "mb", mb, "error", err)
			writeErr = errors.Join(writeErr, fmt.Errorf("write bandwidth_used_mb: %w", err))
		}
	}
	if v, ok := md["redis_used_mb"]; ok && v != "" {
		mb, err := parseUsageMB(v)
		if err != nil {
			s.logger.Warn("tenant_usage event: bad redis_used_mb", "value", v)
		} else if err := s.usage.UpdateRedisUsed(ctx, nodeID, tid, mb); err != nil {
			s.logger.Warn("tenant_usage event: write redis_used_mb failed",
				"tenant_id", tid, "mb", mb, "error", err)
			writeErr = errors.Join(writeErr, fmt.Errorf("write redis_used_mb: %w", err))
		}
	}

	// Runtime metrics: CPU %, concurrent procs, error count.
	// Each event from a single collector typically carries a
	// subset of these (CPUReporter writes cpu+procs; the planned
	// error collector writes error_count). The -1 sentinel on
	// the unset fields tells the repo to leave that column
	// untouched.
	hasCPU := md["cpu_pct_5min"] != "" || md["concurrent_procs"] != "" || md["error_count_5min"] != ""
	if hasCPU {
		cpuPct := -1.0
		procs := -1
		errs := -1
		if v := md["cpu_pct_5min"]; v != "" {
			if parsed, err := parseFloat64(v); err != nil {
				s.logger.Warn("tenant_usage event: bad cpu_pct_5min", "value", v)
			} else {
				cpuPct = parsed
			}
		}
		if v := md["concurrent_procs"]; v != "" {
			if parsed, valid := parseUsageInt(v); !valid {
				s.logger.Warn("tenant_usage event: bad concurrent_procs", "value", v)
			} else {
				procs = parsed
			}
		}
		if v := md["error_count_5min"]; v != "" {
			if parsed, valid := parseUsageInt(v); !valid {
				s.logger.Warn("tenant_usage event: bad error_count_5min", "value", v)
			} else {
				errs = parsed
			}
		}
		// Only call if at least one field parsed successfully —
		// the writer skips columns at the SQL level for negative
		// inputs, but issuing a no-op UPDATE just to bump
		// updated_at would be wasteful.
		if cpuPct >= 0 || procs >= 0 || errs >= 0 {
			if err := s.usage.UpdateRuntimeUsage(ctx, nodeID, tid, cpuPct, procs, errs); err != nil {
				s.logger.Warn("tenant_usage event: write runtime usage failed",
					"tenant_id", tid, "cpu", cpuPct, "procs", procs, "errors", errs, "error", err)
				writeErr = errors.Join(writeErr, fmt.Errorf("write runtime usage: %w", err))
			}
		}
	}

	// Memory usage from the agent's memory reporter. memory_limit_mb
	// is optional (0 = no cgroup ceiling); a memory event carries used
	// and, when a ceiling is set, the limit. A negative sentinel leaves
	// the column untouched at the SQL layer.
	if md["memory_used_mb"] != "" || md["memory_limit_mb"] != "" {
		usedMB := int64(-1)
		limitMB := int64(-1)
		if v := md["memory_used_mb"]; v != "" {
			if parsed, err := parseUsageMB(v); err != nil {
				s.logger.Warn("tenant_usage event: bad memory_used_mb", "value", v)
			} else {
				usedMB = parsed
			}
		}
		if v := md["memory_limit_mb"]; v != "" {
			if parsed, err := parseUsageMB(v); err != nil {
				s.logger.Warn("tenant_usage event: bad memory_limit_mb", "value", v)
			} else {
				limitMB = parsed
			}
		}
		if usedMB >= 0 || limitMB >= 0 {
			if err := s.usage.UpdateMemoryUsage(ctx, nodeID, tid, usedMB, limitMB); err != nil {
				s.logger.Warn("tenant_usage event: write memory usage failed",
					"tenant_id", tid, "used_mb", usedMB, "limit_mb", limitMB, "error", err)
				writeErr = errors.Join(writeErr, fmt.Errorf("write memory usage: %w", err))
			}
		}
	}
	return writeErr
}

// applyCertRenewed rolls cert metadata reported by the agent
// onto every domain in the bundle. The bundle event metadata
// carries:
//
//	domains      — Go-style slice repr ("[a.com b.com]"); we split
//	expires_at   — RFC3339
//	issuer       — cert issuer CN
//	fingerprint  — sha256 hex (newer agents); empty on older agents
//
// One bundle covers N domains; we update each row individually so
// a future per-domain detail panel can show its own row's data.
// Only domains homed on nodeID are written. A bundle also names hosts
// that have no domains row (www and other aliases); those and any
// domain homed elsewhere are skipped.
func (s *Service) applyCertRenewed(ctx context.Context, nodeID uuid.UUID, md map[string]string) {
	if s.domains == nil {
		return
	}
	domainsRaw := md["domains"]
	if domainsRaw == "" {
		return
	}
	expiresStr := md["expires_at"]
	if expiresStr == "" {
		return
	}
	expiresAt, err := time.Parse(time.RFC3339, expiresStr)
	if err != nil {
		s.logger.Warn("cert_renewed event: bad expires_at", "node_id", nodeID, "value", expiresStr, "error", err)
		return
	}
	issuer := md["issuer"]
	fingerprint := md["fingerprint"]

	// "[a.com b.com]" → ["a.com", "b.com"]. Defensive parse: trim
	// brackets, split on whitespace, drop empties. The agent's
	// renderer is `fmt.Sprintf("%v", bundle.Domains)` which produces
	// this exact shape today; if it ever changes the mismatch is
	// surfaced as "no domains updated" rather than a panic.
	trimmed := strings.TrimSpace(domainsRaw)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	for _, name := range strings.Fields(trimmed) {
		home, err := s.domains.DomainHome(ctx, nodeID, name)
		if err != nil {
			s.logger.Warn("cert_renewed event: resolve domain placement failed",
				"node_id", nodeID, "domain", name, "error", err)
			continue
		}
		if home != models.ResourceOnNode {
			s.dropUnplaced("cert_renewed", nodeID, home, "domain", name)
			continue
		}
		if err := s.domains.UpdateSSLStatus(ctx, nodeID, name, expiresAt, issuer, fingerprint); err != nil {
			s.logger.Warn("cert_renewed event: write SSL status failed",
				"node_id", nodeID, "domain", name, "error", err)
		}
	}
}

// applyMailboxUsage rolls one mailbox's used_mb forward from the
// agent's `doveadm quota get` reading. Metadata vocabulary:
//
//	address  — full RFC-style address ("info@example.com")
//	used_mb  — integer
//
// Only a mailbox homed on nodeID is written. Mailboxes the panel
// doesn't know about (deleted on the panel side but still on disk) and
// mailboxes homed on another node are dropped.
func (s *Service) applyMailboxUsage(ctx context.Context, nodeID uuid.UUID, md map[string]string) error {
	if s.mailbox == nil {
		return nil
	}
	addr := md["address"]
	if addr == "" || strings.ContainsRune(addr, '\x00') {
		return nil
	}
	usedStr := md["used_mb"]
	if usedStr == "" {
		return nil
	}
	used, valid := parseUsageInt(usedStr)
	if !valid {
		s.logger.Warn("mailbox_usage event: bad used_mb", "node_id", nodeID, "value", usedStr)
		return nil
	}
	home, err := s.mailbox.MailboxHome(ctx, nodeID, addr)
	if err != nil {
		s.logger.Warn("mailbox_usage event: resolve mailbox placement failed",
			"node_id", nodeID, "address", addr, "error", err)
		return fmt.Errorf("resolve mailbox placement: %w", err)
	}
	if home != models.ResourceOnNode {
		s.dropUnplaced("mailbox_usage", nodeID, home, "address", addr)
		return nil
	}
	if err := s.mailbox.UpdateUsageOnNode(ctx, nodeID, addr, used); err != nil {
		s.logger.Warn("mailbox_usage event: write used_mb failed",
			"node_id", nodeID, "address", addr, "used_mb", used, "error", err)
		return fmt.Errorf("write mailbox used_mb: %w", err)
	}
	return nil
}

// dropUnplaced records a side effect skipped because the resource an
// event names is not homed on the reporting node. A resource on another
// node is what a compromised or misconfigured agent would send, so it
// is a warning; an unknown one is routine (a tenant deleted on the
// panel whose samples are still in flight, a certificate alias).
func (s *Service) dropUnplaced(eventType string, nodeID uuid.UUID, home models.ResourceHome, key string, value any) {
	if home == models.ResourceOnOtherNode {
		s.logger.Warn("dropped event side effect for a resource homed on another node",
			"event_type", eventType, "node_id", nodeID, key, value)
		return
	}
	s.logger.Debug("dropped event side effect for an unknown resource",
		"event_type", eventType, "node_id", nodeID, key, value)
}

func parseUsageTenantID(value string) (uuid.UUID, bool) {
	id, err := uuid.Parse(value)
	return id, err == nil
}

// parseUsageInt fits the mailbox and runtime counters stored as SQL INTEGER.
func parseUsageInt(value string) (int, bool) {
	n, err := strconv.ParseUint(value, 10, 31)
	return int(n), err == nil
}

// parseInt64 accepts unsigned decimal usage that fits a signed BIGINT.
func parseInt64(v string) (int64, error) {
	n, err := strconv.ParseUint(v, 10, 63)
	if err != nil {
		return 0, err
	}
	return int64(n), nil
}

// maxUsageMB is one EiB, far above any real host. Fleet totals sum these
// columns into a BIGINT, so one value near its limit would fail them all.
const maxUsageMB = 1 << 40

func parseUsageMB(v string) (int64, error) {
	mb, err := parseInt64(v)
	if err == nil && mb > maxUsageMB {
		return 0, errors.New("size out of range")
	}
	return mb, err
}

var plainDecimal = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// parseFloat64 parses cpu_pct_5min ("12.34" / "100.00" /
// "0.0"). Strict — leading/trailing whitespace, sign characters,
// hex floats, scientific notation are all rejected so a malformed
// agent can't smuggle a non-numeric value through.
func parseFloat64(v string) (float64, error) {
	if !plainDecimal.MatchString(v) {
		return 0, errors.New("not a plain decimal")
	}
	return strconv.ParseFloat(v, 64)
}

// parseNodeID validates the incoming string node_id. Empty and
// unparseable IDs are InvalidArgument; valid UUIDs that happen not to
// exist in the nodes table surface later as NotFound via the FK
// violation check.
func parseNodeID(raw string) (uuid.UUID, error) {
	if raw == "" {
		return uuid.Nil, status.Error(codes.InvalidArgument, "node_id is required")
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, status.Errorf(codes.InvalidArgument, "node_id is not a valid UUID: %v", err)
	}
	return id, nil
}

// isFKViolation detects a Postgres foreign-key error (SQLSTATE 23503)
// wrapped anywhere in the error chain. Used to translate "agent
// heartbeat/event for a node we don't know" into gRPC NotFound.
func isFKViolation(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == "23503"
	}
	return false
}

// A SQLSTATE alone cannot tell whether the event caused the failure.
// Only severity has a length limit, and only the ID and type retain NULs.
// Metrics have no severity column.
func unstorableEvent(err error, id, kind, severity string) bool {
	var pg *pq.Error
	if !errors.As(err, &pg) {
		return false
	}
	switch pg.Code {
	case "22001":
		return utf8.RuneCountInString(severity) > 10
	case "22021":
		return strings.ContainsRune(id, '\x00') || strings.ContainsRune(kind, '\x00')
	case "54000": // an indexed event field exceeds the btree tuple size
		return pg.Routine == "_bt_check_third_page" || pg.Routine == "index_form_tuple" || pg.Routine == "index_form_tuple_context"
	}
	return false
}

// PostgreSQL text and jsonb cannot store NULs in forwarded log lines.
// Keep the original ID for acknowledgements and never merge distinct IDs.
func storageEvent(ev *panelv1.Event) *panelv1.Event {
	clean := func(v string) string { return strings.ReplaceAll(v, "\x00", "") }
	metadata := make(map[string]string, len(ev.Metadata))
	// Prefer the original spelling on collision, then a stable ordering
	// among malformed keys so redelivery always stores the same sample.
	for _, k := range slices.Sorted(maps.Keys(ev.Metadata)) {
		key := clean(k)
		if _, exists := metadata[key]; !exists || key == k {
			metadata[key] = clean(ev.Metadata[k])
		}
	}
	return &panelv1.Event{
		EventId: ev.EventId, EventType: ev.EventType, OccurredAt: ev.OccurredAt,
		Severity: clean(ev.Severity), ResourceType: clean(ev.ResourceType),
		ResourceId: clean(ev.ResourceId), Message: clean(ev.Message), Metadata: metadata,
	}
}

// encodeMetadata marshals the wire-format map into the JSONB form
// stored in node_events.metadata. An empty or nil map is written as
// the JSON object "{}" to match the column's NOT NULL default.
func encodeMetadata(m map[string]string) json.RawMessage {
	if len(m) == 0 {
		return json.RawMessage("{}")
	}
	b, err := json.Marshal(m)
	if err != nil {
		// Fall back to empty JSON object; losing the metadata is
		// strictly better than losing the whole event.
		return json.RawMessage("{}")
	}
	return json.RawMessage(b)
}

// RenewCert signs a fresh agent cert from the supplied CSR. The caller
// MUST already hold a valid mTLS cert (the current one being renewed);
// this runs behind the same RequireAndVerifyClientCert + revocation
// hook and node-identity interceptor as every other ControlService RPC,
// so the peer-CN check below is a redundant-by-design tripwire for a
// cert/body mismatch rather than the primary authentication.
//
// Handshake summary:
//  1. Parse and validate the supplied node_id.
//  2. Pull the peer's client cert from the grpc.Peer and verify its
//     CommonName matches the claimed node_id.
//  3. Look up the node. Reject revoked nodes with FailedPrecondition
//     and a leaf the node no longer trusts with PermissionDenied (both
//     should have been caught by VerifyPeerCertificateRevoked already;
//     this is the defense-in-depth).
//  4. Rate-limit: reject renewals attempted within MinRenewalInterval
//     of the existing agent_cert_not_after shift (the last renewal
//     stamp). ResourceExhausted, retryable.
//  5. Parse the CSR DER, verify its self-signature, require
//     Subject.CommonName == node_id.
//  6. Sign with the CA, 1-year validity, client-auth EKU.
//  7. Persist the new fingerprint + not_after via
//     NodeRepo.UpdateAgentCert, keeping the presented leaf accepted
//     for PreviousLeafOverlap. The presented leaf, not the recorded
//     one, is kept: after a lost response the agent retries with the
//     leaf it still holds, and the undelivered one must not replace it.
//  8. Return PEM + not_after. The agent writes both to disk and
//     hot-swaps its CertStore.
func (s *Service) RenewCert(ctx context.Context, req *panelv1.CertRenewalRequest) (*panelv1.CertRenewalResponse, error) {
	if s.ca == nil || s.nodes == nil {
		// Deployment runs HTTP-only (no CA configured). Matches the
		// admin-side "ca_not_configured" signal; gRPC clients see
		// Unimplemented which is the protocol-correct way to say
		// "this server does not offer that RPC today".
		return nil, status.Error(codes.Unimplemented, "ca not configured on this panel")
	}

	nodeID, err := parseNodeID(req.GetNodeId())
	if err != nil {
		return nil, err
	}

	// Peer cert CN validation. If the connection has no peer cert
	// (e.g. insecure test harness) we refuse — RenewCert is only
	// callable over mTLS.
	presented, err := peerLeaf(ctx)
	if err != nil {
		return nil, err
	}
	if peerCN := presented.Subject.CommonName; peerCN != nodeID.String() {
		s.logger.Warn("renew cert: peer CN / node_id mismatch",
			"peer_cn", peerCN, "body_node_id", nodeID)
		return nil, status.Errorf(codes.PermissionDenied,
			"peer cert CN %q does not match body node_id %s", peerCN, nodeID)
	}
	presentedFP := ca.CertFingerprint(presented.Raw)

	node, err := s.nodes.FindByID(ctx, nodeID)
	if err != nil {
		s.logger.Error("renew cert: node lookup failed", "node_id", nodeID, "error", err)
		return nil, status.Errorf(codes.Internal, "node lookup failed: %v", err)
	}
	if node == nil {
		return nil, status.Errorf(codes.NotFound, "unknown node %s", nodeID)
	}
	if node.RevokedAt != nil {
		// Defense in depth: the handshake-layer check should have
		// rejected this already, but stop here loudly if it slipped.
		return nil, status.Errorf(codes.FailedPrecondition, "node %s is revoked", nodeID)
	}
	if err := node.AgentCertTrust().Check(presentedFP, s.now()); err != nil {
		s.logger.Warn("renew cert: presented leaf is not trusted for the node",
			"node_id", nodeID, "fingerprint", presentedFP)
		return nil, status.Errorf(codes.PermissionDenied, "node %s: %v", nodeID, err)
	}

	// A node whose agent_cert_not_after is nil (bootstrap incomplete)
	// should not be renewing; treat as FailedPrecondition.
	if node.AgentCertNotAfter == nil {
		return nil, status.Errorf(codes.FailedPrecondition,
			"node %s has no bootstrap cert to renew", nodeID)
	}
	// Rate limit on the stored issuance timestamp. This used to be
	// computed as `not_after - certValidity`, which silently broke
	// whenever the stored cert's actual lifetime differed from the
	// constant — a 2-year cert produced an issuance 2 years in the
	// past (rate-limit window already expired); a 30-day test cert
	// produced an issuance in the future (renewal blocked forever).
	// agent_cert_issued_at is written by both bootstrap and renewal,
	// so it's always the real issuance time of the live cert.
	issuedAt := node.AgentCertIssuedAt
	if issuedAt == nil {
		// Bootstrap predates this column. The migration backfilled
		// `bootstrapped_at` into it; if a row got here with both
		// columns nil despite a non-nil `agent_cert_not_after`, it
		// was hand-edited and we treat it as renewable rather than
		// permanently blocking.
		issuedAt = node.BootstrappedAt
	}
	if issuedAt != nil {
		if since := s.now().Sub(*issuedAt); since < MinRenewalInterval {
			return nil, status.Errorf(codes.ResourceExhausted,
				"node %s renewed too recently; retry in %s",
				nodeID, MinRenewalInterval-since)
		}
	}

	// Parse + sign the CSR.
	csrDER := req.GetCsr()
	if len(csrDER) == 0 {
		return nil, status.Error(codes.InvalidArgument, "csr is required")
	}
	parsed, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "parse csr: %v", err)
	}
	if parsed.Subject.CommonName != nodeID.String() {
		return nil, status.Errorf(codes.InvalidArgument,
			"csr CommonName %q must equal node_id %s",
			parsed.Subject.CommonName, nodeID)
	}

	notAfter := s.now().UTC().Add(certValidity)
	certPEM, err := s.ca.SignCSR(csrDER, ca.SignOpts{
		CommonName: nodeID.String(),
		NotAfter:   notAfter,
		IsClient:   true,
	})
	if err != nil {
		s.logger.Error("renew cert: sign failed", "node_id", nodeID, "error", err)
		return nil, status.Errorf(codes.Internal, "sign csr: %v", err)
	}

	// Fingerprint the DER leaf so node_health / admin UI show a
	// stable identifier even if the PEM changes by whitespace.
	fingerprint, err := fingerprintLeafPEM(certPEM)
	if err != nil {
		s.logger.Error("renew cert: fingerprint failed", "node_id", nodeID, "error", err)
		return nil, status.Errorf(codes.Internal, "fingerprint cert: %v", err)
	}

	renewedAt := s.now().UTC()
	overlapEnd := renewedAt.Add(PreviousLeafOverlap)
	if node.AgentCertPrevFP != nil && *node.AgentCertPrevFP == presentedFP && node.AgentCertPrevValidUntil != nil {
		// A retry must not keep an old credential trusted indefinitely.
		overlapEnd = *node.AgentCertPrevValidUntil
	}
	if err := s.nodes.UpdateAgentCert(ctx, nodeID, models.AgentCertRotation{
		ExpectedFingerprint: node.AgentCertFP,
		Fingerprint:         fingerprint,
		NotAfter:            notAfter,
		IssuedAt:            renewedAt,
		PrevFingerprint:     presentedFP,
		PrevValidUntil:      overlapEnd,
	}); err != nil {
		if errors.Is(err, models.ErrAgentCertChanged) {
			return nil, status.Error(codes.Aborted, "node certificate trust changed; retry renewal")
		}
		s.logger.Error("renew cert: persist failed", "node_id", nodeID, "error", err)
		return nil, status.Errorf(codes.Internal, "persist renewal: %v", err)
	}

	s.logger.Info("renewed agent cert",
		"node_id", nodeID, "fingerprint", fingerprint, "not_after", notAfter)

	return &panelv1.CertRenewalResponse{
		CertPem:  certPEM,
		NotAfter: timestamppb.New(notAfter),
	}, nil
}

// certValidity matches the bootstrap issuance. Kept in one place so
// an operator who wants shorter-lived certs flips both paths.
const certValidity = 365 * 24 * time.Hour

// peerCommonName extracts the leaf certificate's CN from a grpc
// peer's verified TLS chain. Returns PermissionDenied on any failure
// — an RPC that landed here without a verified client cert is either
// a config bug (mTLS not required) or a truly unauthenticated caller,
// and either case fails closed.
func peerCommonName(ctx context.Context) (string, error) {
	leaf, err := peerLeaf(ctx)
	if err != nil {
		return "", err
	}
	return leaf.Subject.CommonName, nil
}

// peerLeaf returns the verified client leaf of a grpc peer, with the
// same fail-closed rules as peerCommonName.
func peerLeaf(ctx context.Context) (*x509.Certificate, error) {
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil {
		return nil, status.Error(codes.PermissionDenied, "no peer info")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return nil, status.Error(codes.PermissionDenied, "peer auth info not TLS")
	}
	if len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.VerifiedChains[0]) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no verified client cert")
	}
	return tlsInfo.State.VerifiedChains[0][0], nil
}

// fingerprintLeafPEM extracts the first CERTIFICATE block from certPEM
// and returns its SHA-256 fingerprint as "sha256:<hex>", matching the
// format the bootstrap flow stores.
func fingerprintLeafPEM(certPEM []byte) (string, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("no CERTIFICATE block")
	}
	return ca.CertFingerprint(block.Bytes), nil
}
