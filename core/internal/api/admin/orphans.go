package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// Orphan-event vocabulary. Kept as strings here (rather than importing
// the orphans package constants) so the admin package stays decoupled
// from the scanner internals — this handler only cares about the
// values that land in node_events.
const (
	orphanDetected  = "orphan_detected"
	resourceMissing = "resource_missing"
)

// OrphanEntry is one row in the orphan-resolution UI. Merges the
// node_event row with the parsed metadata so the frontend doesn't
// need to unmarshal JSON on every render.
type OrphanEntry struct {
	EventID      string    `json:"event_id"`
	Kind         string    `json:"kind"` // "orphan_detected" | "resource_missing"
	Severity     string    `json:"severity"`
	NodeID       string    `json:"node_id"`
	TenantID     string    `json:"tenant_id"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	Message      string    `json:"message"`
	OccurredAt   time.Time `json:"occurred_at"`
	ReceivedAt   time.Time `json:"received_at"`
}

// orphansHardCap caps the per-kind fetch to keep memory bounded.
// Surfaced via `truncated` in the response so the UI can render
// "showing N of M" or page through with the offset query param.
const orphansHardCap = 500

// ListOrphans returns every orphan_detected / resource_missing event
// across the fleet, newest first. Paginated through the same
// offset/limit query params as /fleet/events.
//
// The feed is intentionally read-only here — the delete action lives
// on a separate endpoint so the GET path stays cacheable / idempotent
// and the action path is an explicit POST.
func (h *Handler) ListOrphans(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := repo.EventFilter{}
	if raw := q.Get("node_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
			return
		}
		filter.NodeID = id
	}

	// Pull both kinds in one pass and split client-side rather than
	// running two queries — node_events is indexed on event_type so
	// a single ORDER-BY-received-at scan is still cheap, and the
	// join in the frontend would force mutual ordering by hand.
	//
	// EventFilter doesn't support an IN list today; we work around
	// it by querying the union via two calls and merging. Ordering
	// is preserved by the repo's received_at DESC → merge-sort is
	// stable as long as both slices stay ordered.
	// UnresolvedOnly so adopt + delete actions drop their target out
	// of the feed once the operator acts on the row. Resolved rows
	// stay in node_events for audit but never reappear in the
	// drift-and-orphans UI.
	detected, totalDetected, err := h.nodeEvents.ListFiltered(r.Context(), repo.EventFilter{
		NodeID: filter.NodeID, EventType: orphanDetected, Limit: orphansHardCap, UnresolvedOnly: true,
	})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "orphans_list_failed")
		return
	}
	missing, totalMissing, err := h.nodeEvents.ListFiltered(r.Context(), repo.EventFilter{
		NodeID: filter.NodeID, EventType: resourceMissing, Limit: orphansHardCap, UnresolvedOnly: true,
	})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "orphans_list_failed")
		return
	}

	merged := mergeByReceivedDesc(detected, missing)
	out := make([]OrphanEntry, 0, len(merged))
	for _, e := range merged {
		var meta struct {
			TenantID string `json:"tenant_id"`
		}
		_ = json.Unmarshal(e.Metadata, &meta) //nolint:errcheck // metadata may be {} for older rows
		out = append(out, OrphanEntry{
			EventID:      e.EventID,
			Kind:         e.EventType,
			Severity:     e.Severity,
			NodeID:       e.NodeID.String(),
			TenantID:     meta.TenantID,
			ResourceType: e.ResourceType,
			ResourceID:   e.ResourceID,
			Message:      e.Message,
			OccurredAt:   e.OccurredAt,
			ReceivedAt:   e.ReceivedAt,
		})
	}

	// total = matching rows in the DB; returned = actually shipped to
	// the client. Surfacing both lets the UI honestly say "showing
	// 1000 of 1234" instead of pretending all 1234 fit in the
	// response when only the hard-capped 1000 do.
	total := totalDetected + totalMissing
	truncated := total > len(out)

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"orphans":   out,
		"total":     total,
		"returned":  len(out),
		"truncated": truncated,
	})
}

// mergeByReceivedDesc interleaves two already-DESC-sorted slices into
// one DESC-sorted slice. Linear merge — no full sort needed because
// each input is already ordered on received_at.
func mergeByReceivedDesc(a, b []models.NodeEvent) []models.NodeEvent {
	out := make([]models.NodeEvent, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].ReceivedAt.After(b[j].ReceivedAt) {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	out = append(out, a[i:]...)
	out = append(out, b[j:]...)
	return out
}

type deleteOrphanRequest struct {
	NodeID       string `json:"node_id"`
	TenantID     string `json:"tenant_id"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
}

// DeleteOrphan pushes a targeted ApplyChange DELETE against the
// owning agent for an agent-side resource the panel never authorised.
// Meant for operator-triggered cleanup of orphan_detected events: the
// agent has a resource, the panel has nothing to link it to, and the
// operator has decided to drop it.
//
// The resource_type determines which oneof branch of ChangeRequest
// the agent dispatcher routes on. "tenant"-level orphans require a
// full tenant teardown (user rows, home dir, etc.) that is outside
// this endpoint's scope — those surface as 400 unsupported for now
// and are documented as a roadmap follow-up.
//
// The panel must not own the resource. A live panel row with the same
// name, under this tenant or any other, means the event is stale or
// the agent holds a stray copy of something in use; the agent removes
// artifacts by name, so the DELETE would take the live resource with
// it. Those requests fail with 409 resource_owned_by_panel and never
// reach the agent.
func (h *Handler) DeleteOrphan(w http.ResponseWriter, r *http.Request) {
	var req deleteOrphanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.NodeID == "" || req.TenantID == "" || req.ResourceType == "" || req.ResourceID == "" {
		httputil.RespondError(w, http.StatusBadRequest, "missing_required_fields")
		return
	}
	nodeID, err := uuid.Parse(req.NodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	change, err := buildDeleteChange(req.TenantID, req.ResourceType, req.ResourceID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	ok, err := h.nodeEvents.HasUnresolvedOrphanDetected(r.Context(), nodeID, req.TenantID, req.ResourceType, req.ResourceID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "orphan_event_lookup_failed")
		return
	}
	if !ok {
		httputil.RespondError(w, http.StatusConflict, "orphan_event_not_found")
		return
	}
	// Unknown or deleted tenants can leave resources to clean up. A live
	// tenant on another node is not authority to mutate that node's state.
	if accountID, parseErr := uuid.Parse(req.TenantID); parseErr == nil {
		acct, err := h.accounts.FindByID(r.Context(), accountID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
			return
		}
		if acct != nil && acct.Status != models.StatusDeleted && (acct.NodeID == nil || *acct.NodeID != nodeID) {
			httputil.RespondError(w, http.StatusConflict, "tenant_not_homed_on_node")
			return
		}
	}

	owners, err := h.resourceRefs.Owners(r.Context(), req.ResourceType, req.ResourceID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "resource_owner_lookup_failed")
		return
	}
	if len(owners) == 0 && req.ResourceType == "database" {
		owners, err = databaseOrphanOwners(r.Context(), nodeID, req.TenantID, req.ResourceID, h.resourceRefs, h.applyPusher)
		if err != nil {
			httputil.RespondError(w, http.StatusBadGateway, fmt.Sprintf("database delete ownership check failed: %v", err))
			return
		}
	}
	if len(owners) > 0 {
		ids := make([]string, len(owners))
		for i, id := range owners {
			ids[i] = id.String()
		}
		httputil.RespondError(w, http.StatusConflict, "resource_owned_by_panel: "+strings.Join(ids, ","))
		return
	}

	// Detach from the request context so a closed browser tab does
	// not leave a half-completed delete. 30s is generous for an
	// ApplyChange DELETE which typically completes in under a second.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result, err := h.applyPusher.PushWithRetry(ctx, nodeID, change, service.DefaultRetryPolicy())
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, fmt.Sprintf("agent push failed: %v", err))
		return
	}
	if result != nil && !result.Success {
		httputil.RespondError(w, http.StatusConflict, fmt.Sprintf("agent rejected delete: %s", result.Message))
		return
	}

	h.audit.Log(r, models.AuditDelete, "orphan", req.ResourceID, map[string]string{
		"node":          req.NodeID,
		"resource_type": req.ResourceType,
		"tenant_id":     req.TenantID,
	})

	// Mark the originating event resolved so it drops out of the
	// drift-and-orphans feed. Best-effort: the agent already deleted
	// the resource, so the operator's intent is realised even if the
	// bookkeeping fails, and the next orphan scan resolves the row once
	// it no longer sees the drift.
	if err := h.nodeEvents.ResolveByResource(r.Context(), nodeID, req.ResourceType, req.ResourceID); err != nil {
		slog.WarnContext(r.Context(), "orphan delete: resolve event failed",
			"node_id", nodeID, "resource_type", req.ResourceType, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

type orphanOwnerLookup interface {
	Owners(context.Context, string, string) ([]uuid.UUID, error)
}

type orphanResourceReader interface {
	GetResource(context.Context, uuid.UUID, string, string, string) (*agentv1.GetResourceResponse, error)
}

// The agent drops the database's owner login as well as the database. The
// orphan's name alone cannot reveal whether that login is still in use.
func databaseOrphanOwners(ctx context.Context, nodeID uuid.UUID, tenantID, name string, refs orphanOwnerLookup, agent orphanResourceReader) ([]uuid.UUID, error) {
	resp, err := agent.GetResource(ctx, nodeID, tenantID, "database", name)
	if err != nil {
		return nil, fmt.Errorf("read orphan database: %w", err)
	}
	db := resp.GetDatabase()
	if db == nil || db.Name != name || db.Engine == "" {
		return nil, errors.New("agent returned invalid database")
	}
	if db.Username == "" {
		return nil, nil
	}
	return refs.Owners(ctx, "database_user", db.Engine+":"+db.Username)
}

// buildDeleteChange maps the scanner's ResourceType vocabulary onto
// the ChangeRequest oneof. Identifying fields only — the agent
// looks up its stored record by tenant_id + the key field
// (name / address / source / etc.) and does not need the full payload
// for a delete.
func buildDeleteChange(tenantID, resourceType, resourceID string) (*agentv1.ChangeRequest, error) {
	req := &agentv1.ChangeRequest{
		TenantId: tenantID,
		Type:     agentv1.ChangeType_DELETE,
	}
	switch resourceType {
	case "domain":
		req.Change = &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: resourceID}}
	case "email":
		req.Change = &agentv1.ChangeRequest_Email{Email: &agentv1.EmailAccount{Address: resourceID}}
	case "database":
		req.Change = &agentv1.ChangeRequest_Database{Database: &agentv1.Database{Name: resourceID}}
	case "subdomain":
		req.Change = &agentv1.ChangeRequest_Subdomain{Subdomain: &agentv1.Subdomain{Name: resourceID}}
	case "email_forwarder":
		source, destination, err := splitForwarderResourceID(resourceID)
		if err != nil {
			return nil, err
		}
		req.Change = &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{Source: source, Destination: destination}}
	case "database_user":
		// The agent keys database users as "<engine>:<username>".
		engine, username, ok := strings.Cut(resourceID, ":")
		if !ok || engine == "" || username == "" {
			return nil, fmt.Errorf("invalid database user id: %q", resourceID)
		}
		req.Change = &agentv1.ChangeRequest_DatabaseUser{DatabaseUser: &agentv1.DatabaseUser{Engine: engine, Username: username}}
	case "cron_job":
		req.Change = &agentv1.ChangeRequest_CronJob{CronJob: &agentv1.CronJob{Id: resourceID}}
	case "tenant":
		return nil, errors.New("tenant-level orphan delete is not supported via this endpoint")
	default:
		return nil, fmt.Errorf("unsupported resource type: %s", resourceType)
	}
	return req, nil
}

// splitForwarderResourceID splits the agent's "<source>:<destination>"
// forwarder id at its first colon; a valid source never contains one. Both
// halves are required: the agent deletes every destination of a source named
// alone.
func splitForwarderResourceID(id string) (source, destination string, err error) {
	source, destination, ok := strings.Cut(id, ":")
	if !ok || source == "" || destination == "" {
		return "", "", fmt.Errorf("invalid email forwarder id: %q", id)
	}
	return source, destination, nil
}
