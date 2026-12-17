package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/dbident"
	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// pgUniqueViolation is the SQLSTATE 23505 code surfaced by lib/pq when
// a UNIQUE constraint is violated. Each per-type adopter uses it to
// turn a racing duplicate insert into a clean 409 instead of a leaky
// 500 with the constraint's name in the message.
const pgUniqueViolation = "23505"

// EventOrphanAdopted is the node_events row written when an admin
// adopts an agent-side orphan into the panel. Operators see it in
// the fleet event feed alongside cert lifecycle and reconciler drift,
// so a resolution is a first-class lifecycle observation rather than
// invisible to anyone not watching the audit log.
const EventOrphanAdopted = "orphan_adopted"

// adoptOrphanRequest is the body of POST /api/admin/fleet/orphans/adopt.
// node_id / tenant_id / resource_type / resource_id mirror the delete
// payload so the frontend can reuse its row-action plumbing. The
// optional domain_* fields are consumed only when resource_type is
// "domain"; other types fetch every field from the agent via
// GetResource and ignore these.
type adoptOrphanRequest struct {
	NodeID       string `json:"node_id"`
	TenantID     string `json:"tenant_id"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`

	DomainType   string `json:"domain_type,omitempty"`
	DocumentRoot string `json:"document_root,omitempty"`
}

// adoptOutcome is what each per-type adopter returns on success.
// auditMeta lands in the audit log; response is the JSON body returned
// to the operator (per-type so the caller knows what was inserted —
// e.g. domain_id vs subdomain_id).
type adoptOutcome struct {
	auditMeta map[string]string
	response  map[string]interface{}
}

// adoptError carries the HTTP status code + machine-readable message
// each adopter wants surfaced. Using a struct rather than wrapping in
// a regular error keeps the handler code from re-deriving status from
// the message.
type adoptError struct {
	code    int
	message string
}

func adoptErrf(code int, format string, args ...interface{}) *adoptError {
	return &adoptError{code: code, message: fmt.Sprintf(format, args...)}
}

// AdoptOrphan creates the missing panel-side row for an agent-side
// resource. Adoption MUST NOT cause a redundant CREATE push back to
// the agent: every per-type adopter writes through the plan-limit guard,
// never through EventDispatcher (AgentPushHooks subscribes to .created
// events and would otherwise turn the insert into an outbound push).
//
// Type dispatch:
//   - domain          → operator-overridable type/document_root with
//     agent fallback for document_root
//   - subdomain       → parent-domain lookup + agent fetch
//   - database        → agent fetch (engine, username)
//   - email           → parent-domain lookup + agent fetch
//     (password_hash, quota)
//   - email_forwarder → parent-domain lookup + agent fetch (destination)
//   - tenant          → 400, full account creation out of scope
//
// Tenant adoption requires creating user + account + node-pinning +
// every plan-derived limit, which is not what this endpoint is for —
// operators take that path through admin /accounts.
func (h *Handler) AdoptOrphan(w http.ResponseWriter, r *http.Request) {
	var req adoptOrphanRequest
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
	if err := validateAdoptResourceType(req.ResourceType); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	accountID, err := uuid.Parse(req.TenantID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_tenant_id")
		return
	}

	acct, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	if acct == nil || acct.Status == models.StatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "tenant_not_found")
		return
	}
	if acct.Kind == models.KindStatic {
		httputil.RespondError(w, http.StatusConflict, "not_available_on_static")
		return
	}
	// The event is the reporting agent's word for what it holds. Only a
	// tenant placed on that node can own it; otherwise one node's
	// orphan_detected row could attach panel rows to a tenant it does not
	// host.
	if acct.NodeID == nil || *acct.NodeID != nodeID {
		httputil.RespondError(w, http.StatusConflict, "tenant_not_homed_on_node")
		return
	}
	user, err := h.users.FindByID(r.Context(), acct.UserID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_lookup_failed")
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
	owners, err := h.resourceRefs.Owners(r.Context(), req.ResourceType, req.ResourceID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "resource_owner_lookup_failed")
		return
	}
	for _, owner := range owners {
		if owner != accountID {
			httputil.RespondError(w, http.StatusConflict, fmt.Sprintf("%s_owned_by_account: %s", req.ResourceType, owner))
			return
		}
	}
	if len(owners) > 0 {
		httputil.RespondError(w, http.StatusConflict, req.ResourceType+"_already_adopted")
		return
	}

	var outcome *adoptOutcome
	var aerr *adoptError
	switch req.ResourceType {
	case "domain":
		outcome, aerr = h.adoptDomain(r.Context(), nodeID, accountID, user.Username, req)
	case "subdomain":
		outcome, aerr = h.adoptSubdomain(r.Context(), nodeID, accountID, req)
	case "database":
		outcome, aerr = h.adoptDatabase(r.Context(), nodeID, accountID, req)
	case "email":
		outcome, aerr = h.adoptEmail(r.Context(), nodeID, accountID, req)
	case "email_forwarder":
		outcome, aerr = h.adoptEmailForwarder(r.Context(), nodeID, accountID, req)
	default:
		// validateAdoptResourceType already filtered; this branch is
		// defense in depth.
		httputil.RespondError(w, http.StatusBadRequest, "unsupported_resource_type")
		return
	}

	if aerr != nil {
		httputil.RespondError(w, aerr.code, aerr.message)
		return
	}

	// Shared post-create bookkeeping. Audit log + orphan_adopted
	// node_event + resolve the originating orphan_detected event so
	// the row drops out of the drift-and-orphans feed.
	auditFields := map[string]string{
		"node":          req.NodeID,
		"resource_type": req.ResourceType,
		"tenant_id":     req.TenantID,
	}
	for k, v := range outcome.auditMeta {
		auditFields[k] = v
	}
	h.audit.Log(r, models.AuditCreate, "orphan", req.ResourceID, auditFields)
	h.emitOrphanAdopted(r.Context(), nodeID, accountID, req, outcome.auditMeta)
	if err := h.nodeEvents.ResolveByResource(r.Context(), nodeID, req.ResourceType, req.ResourceID); err != nil {
		h.audit.Log(r, models.AuditUpdate, "orphan", req.ResourceID, map[string]string{
			"resolve_error": err.Error(),
		})
	}

	httputil.RespondJSON(w, http.StatusCreated, outcome.response)
}

// validateAdoptResourceType allowlists what the endpoint can adopt.
// Tenant remains explicitly out of scope (full account creation is
// not the job of this endpoint); unknown types return a generic
// "unsupported" 400 so the operator gets a clean signal instead of a
// silent drop.
func validateAdoptResourceType(rt string) error {
	switch rt {
	case "domain", "subdomain", "database", "email", "email_forwarder":
		return nil
	case "tenant":
		return errors.New("adoption_unsupported_for_tenant: full account creation is out of scope for this endpoint")
	default:
		return fmt.Errorf("unsupported resource type: %s", rt)
	}
}

// emitOrphanAdopted writes a best-effort node_events row recording
// the adoption. event_id is deterministic on (resource_type,
// resource_id) so a re-fired adopt for the same resource doesn't
// double-row the feed.
func (h *Handler) emitOrphanAdopted(ctx context.Context, nodeID, accountID uuid.UUID, req adoptOrphanRequest, perType map[string]string) {
	meta := map[string]string{"tenant_id": accountID.String()}
	for k, v := range perType {
		meta[k] = v
	}
	encoded, _ := json.Marshal(meta)                   //nolint:errcheck // string map can't fail to marshal
	_, _ = h.nodeEvents.Insert(ctx, &models.NodeEvent{ //nolint:errcheck // best-effort observability write
		NodeID:       nodeID,
		EventID:      "adopt:" + req.ResourceType + ":" + req.ResourceID,
		EventType:    EventOrphanAdopted,
		Severity:     models.EventSeverityInfo,
		ResourceType: req.ResourceType,
		ResourceID:   req.ResourceID,
		Message:      "orphan adopted into panel",
		Metadata:     encoded,
		OccurredAt:   time.Now(),
	})
}

// isAgentNotFound returns true for gRPC NotFound — used to fall
// through to operator-supplied or convention defaults when the
// agent itself doesn't have the resource (e.g. operator clicks
// Adopt on a stale orphan_detected after the agent already
// reconciled the resource away).
func isAgentNotFound(err error) bool {
	return status.Code(err) == codes.NotFound
}

// ----------------------------------------------------------------- domain

func (h *Handler) adoptDomain(ctx context.Context, nodeID, accountID uuid.UUID, username string, req adoptOrphanRequest) (*adoptOutcome, *adoptError) {
	// domains.name is globally UNIQUE — collision can be same-account
	// (already adopted) or cross-account (real drift); both 409 with
	// distinct messages so the operator can tell which.
	conflict, err := h.domains.FindByName(ctx, req.ResourceID)
	if err != nil {
		return nil, adoptErrf(http.StatusInternalServerError, "domain_lookup_failed")
	}
	if conflict != nil {
		if conflict.AccountID == accountID {
			return nil, adoptErrf(http.StatusConflict, "domain_already_adopted")
		}
		return nil, adoptErrf(http.StatusConflict, "domain_owned_by_account: %s", conflict.AccountID)
	}

	// Auto-fill document_root from the agent if the operator left it
	// blank, so subsequent UPDATE pushes don't carry a divergent path
	// and silently rewrite the agent's nginx vhost.
	enriched := req
	if enriched.DocumentRoot == "" {
		if resp, gerr := h.applyPusher.GetResource(ctx, nodeID, req.TenantID, "domain", req.ResourceID); gerr == nil && resp != nil {
			if d := resp.GetDomain(); d != nil {
				enriched.DocumentRoot = d.GetDocumentRoot()
			}
		}
	}

	dom, berr := buildAdoptDomain(accountID, username, enriched)
	if berr != nil {
		return nil, adoptErrf(http.StatusBadRequest, "%s", berr.Error())
	}
	if cerr := h.limits.AddDomain(ctx, dom); cerr != nil {
		if aerr := adoptionLimitError(cerr); aerr != nil {
			return nil, aerr
		}
		if errors.Is(cerr, domainname.ErrForeignOwner) {
			return nil, adoptErrf(http.StatusConflict, "%s", domainname.ErrForeignOwner)
		}
		if errors.Is(cerr, domainname.ErrTooLong) {
			return nil, adoptErrf(http.StatusUnprocessableEntity, "%s", domainname.ErrTooLong)
		}
		if repo.IsDomainNameConflict(cerr) {
			return nil, adoptErrf(http.StatusConflict, "domain_already_exists")
		}
		return nil, adoptErrf(http.StatusInternalServerError, "create_domain_failed")
	}
	// Domains are adopted one at a time, in any order: each adoption links
	// the parked domains whose site is now known. The domain is in, so a
	// failure here is logged rather than answered.
	if _, lerr := h.domains.LinkParkedByFolder(ctx, accountID); lerr != nil {
		slog.WarnContext(ctx, "link adopted parked domains", "account_id", accountID, "error", lerr)
	}

	return &adoptOutcome{
		auditMeta: map[string]string{
			"domain_id":     dom.ID.String(),
			"document_root": dom.DocumentRoot,
			"domain_type":   dom.Type,
		},
		response: map[string]interface{}{
			"id":            dom.ID,
			"account_id":    dom.AccountID,
			"name":          dom.Name,
			"type":          dom.Type,
			"document_root": dom.DocumentRoot,
			"status":        dom.Status,
		},
	}, nil
}

// buildAdoptDomain returns a populated *models.Domain ready for
// repo.Create. Pure (no DB) so the validation rules can be tested
// without integration setup. Defaults match the panel's main-domain
// stamping convention: `addon` type and `/home/<username>/<name>`
// document_root.
func buildAdoptDomain(accountID uuid.UUID, accountUsername string, req adoptOrphanRequest) (*models.Domain, error) {
	if req.ResourceID == "" {
		return nil, errors.New("missing resource_id")
	}
	domType := req.DomainType
	if domType == "" {
		domType = models.DomainTypeAddon
	}
	switch domType {
	case models.DomainTypeMain, models.DomainTypeAddon, models.DomainTypeParked, models.DomainTypeSubdomain:
	default:
		return nil, fmt.Errorf("invalid domain_type: %s", domType)
	}
	docRoot := req.DocumentRoot
	if docRoot == "" {
		docRoot = fmt.Sprintf("/home/%s/%s", accountUsername, req.ResourceID)
	}
	return &models.Domain{
		AccountID:    accountID,
		Name:         req.ResourceID,
		Type:         domType,
		DocumentRoot: docRoot,
		Status:       models.DomainStatusActive,
	}, nil
}

// -------------------------------------------------------------- subdomain

func (h *Handler) adoptSubdomain(ctx context.Context, nodeID, accountID uuid.UUID, req adoptOrphanRequest) (*adoptOutcome, *adoptError) {
	// Agent reports subdomains as the FQDN (e.g. "blog.example.com").
	// The panel splits it into prefix + parent domain row. If the
	// parent domain isn't adopted yet, surface that as a guidance
	// 409 rather than letting the FK fail at insert.
	prefix, parentName, perr := splitSubdomainFQDN(req.ResourceID)
	if perr != nil {
		return nil, adoptErrf(http.StatusBadRequest, "%s", perr.Error())
	}

	parent, err := h.domains.FindByName(ctx, parentName)
	if err != nil {
		return nil, adoptErrf(http.StatusInternalServerError, "parent_lookup_failed")
	}
	if parent == nil || parent.Status == models.DomainStatusDeleted {
		return nil, adoptErrf(http.StatusConflict, "parent_domain_not_adopted: %s", parentName)
	}
	if parent.AccountID != accountID {
		return nil, adoptErrf(http.StatusConflict, "parent_domain_owned_by_account: %s", parent.AccountID)
	}

	// document_root from the agent. Fall back to the panel convention
	// if the agent is unreachable so the adoption still completes.
	docRoot := ""
	if resp, gerr := h.applyPusher.GetResource(ctx, nodeID, req.TenantID, "subdomain", req.ResourceID); gerr == nil && resp != nil {
		if s := resp.GetSubdomain(); s != nil {
			docRoot = s.GetDocumentRoot()
		}
	}
	if docRoot == "" {
		// SubdomainProvisioner stamps `<parent.document_root>/<prefix>`
		// when the panel creates a fresh subdomain, so reuse that
		// shape here for the offline-adoption fallback.
		docRoot = parent.DocumentRoot + "/" + prefix
	}

	sub := &models.Subdomain{
		DomainID:     parent.ID,
		AccountID:    accountID,
		Prefix:       prefix,
		DocumentRoot: docRoot,
		Status:       models.DomainStatusActive,
	}
	if cerr := h.limits.AddSubdomain(ctx, sub); cerr != nil {
		if aerr := adoptionLimitError(cerr); aerr != nil {
			return nil, aerr
		}
		if errors.Is(cerr, domainname.ErrForeignOwner) {
			return nil, adoptErrf(http.StatusConflict, "%s", domainname.ErrForeignOwner)
		}
		var pqErr *pq.Error
		if errors.Is(cerr, domainname.ErrTaken) || (errors.As(cerr, &pqErr) && string(pqErr.Code) == pgUniqueViolation) {
			return nil, adoptErrf(http.StatusConflict, "subdomain_already_adopted")
		}
		return nil, adoptErrf(http.StatusInternalServerError, "create_subdomain_failed")
	}

	return &adoptOutcome{
		auditMeta: map[string]string{
			"subdomain_id":  sub.ID.String(),
			"domain_id":     parent.ID.String(),
			"prefix":        prefix,
			"document_root": docRoot,
		},
		response: map[string]interface{}{
			"id":            sub.ID,
			"account_id":    sub.AccountID,
			"domain_id":     sub.DomainID,
			"prefix":        sub.Prefix,
			"document_root": sub.DocumentRoot,
			"status":        sub.Status,
		},
	}, nil
}

// splitSubdomainFQDN splits "blog.example.com" → ("blog",
// "example.com") on the first dot. The remainder must itself
// contain a dot so the parent domain row lookup has something
// resolvable. Nested subdomains ("a.b.example.com" → "a" +
// "b.example.com") are accepted at this layer; whether they
// actually adopt depends on whether "b.example.com" exists as a
// panel domain row, which is checked downstream by FindByName.
func splitSubdomainFQDN(fqdn string) (prefix, parent string, err error) {
	idx := strings.IndexByte(fqdn, '.')
	if idx <= 0 || idx == len(fqdn)-1 {
		return "", "", fmt.Errorf("invalid subdomain FQDN: %s", fqdn)
	}
	prefix = fqdn[:idx]
	parent = fqdn[idx+1:]
	if !strings.Contains(parent, ".") {
		return "", "", fmt.Errorf("invalid subdomain FQDN: %s", fqdn)
	}
	return prefix, parent, nil
}

// --------------------------------------------------------------- database

func (h *Handler) adoptDatabase(ctx context.Context, nodeID, accountID uuid.UUID, req adoptOrphanRequest) (*adoptOutcome, *adoptError) {
	// Agent fetch is mandatory here — engine + username come only
	// from agent state. If the agent doesn't have the resource we
	// can't synthesise a valid row, so 502 with a clear message
	// rather than guessing.
	resp, gerr := h.applyPusher.GetResource(ctx, nodeID, req.TenantID, "database", req.ResourceID)
	if gerr != nil {
		if isAgentNotFound(gerr) {
			return nil, adoptErrf(http.StatusNotFound, "database_not_found_on_agent")
		}
		return nil, adoptErrf(http.StatusBadGateway, "agent_unreachable: %v", gerr)
	}
	d := resp.GetDatabase()
	if d == nil {
		return nil, adoptErrf(http.StatusBadGateway, "agent_returned_wrong_type")
	}

	row, aerr := buildAdoptDatabase(accountID, d)
	if aerr != nil {
		return nil, aerr
	}
	if cerr := h.limits.AddDatabase(ctx, row); cerr != nil {
		if aerr := adoptionLimitError(cerr); aerr != nil {
			return nil, aerr
		}
		var pqErr *pq.Error
		switch {
		case errors.Is(cerr, repo.ErrDatabaseNameTaken):
			return nil, adoptErrf(http.StatusConflict, "database_name_taken")
		case errors.Is(cerr, repo.ErrDatabaseUserTaken):
			return nil, adoptErrf(http.StatusConflict, "database_user_taken")
		case errors.As(cerr, &pqErr) && string(pqErr.Code) == pgUniqueViolation:
			return nil, adoptErrf(http.StatusConflict, "database_already_adopted")
		}
		return nil, adoptErrf(http.StatusInternalServerError, "create_database_failed")
	}

	return &adoptOutcome{
		auditMeta: map[string]string{
			"database_id": row.ID.String(),
			"engine":      row.Engine,
			"username":    row.Username,
		},
		response: map[string]interface{}{
			"id":         row.ID,
			"account_id": row.AccountID,
			"name":       row.Name,
			"engine":     row.Engine,
			"username":   row.Username,
		},
	}, nil
}

// buildAdoptDatabase turns the agent's record into a panel row. A tenant
// that named a database or user after a server account before the panel
// refused such names must not get the row back through adoption: deleting
// it later would DROP the system object.
func buildAdoptDatabase(accountID uuid.UUID, d *agentv1.Database) (*models.Database, *adoptError) {
	if dbident.ReservedDatabaseForEngine(d.GetEngine(), d.GetName()) {
		return nil, adoptErrf(http.StatusUnprocessableEntity, "reserved_database_name")
	}
	if d.GetUsername() != "" && dbident.ReservedForEngine(d.GetEngine(), d.GetUsername()) {
		return nil, adoptErrf(http.StatusUnprocessableEntity, "reserved_database_user")
	}
	return &models.Database{
		AccountID: accountID,
		Name:      d.GetName(),
		Engine:    d.GetEngine(),
		Username:  d.GetUsername(),
	}, nil
}

// ------------------------------------------------------------------ email

// adoptedEmailRow turns the agent's record of a mailbox into a panel row.
// The mailbox keeps the suspension the node enforces, so the next push does
// not restore service the tenant withdrew.
func adoptedEmailRow(accountID, domainID uuid.UUID, local string, e *agentv1.EmailAccount) *models.EmailAccount {
	// Agent reports quota in bytes; panel stores MB. Round down so
	// the panel's view never claims more quota than the agent will
	// honour. quota_bytes==0 means unlimited per the proto comment;
	// preserve that as 0 on the panel side too.
	//
	// QuotaBytes is uint64 on the wire; the panel's QuotaMB is int
	// (matching the column type). After dividing by 1 MiB the value
	// is bounded above by ~16 EiB / 1 MiB, which still doesn't fit in
	// a 32-bit int. Clamp to math.MaxInt32 so a hostile agent can't
	// poison the conversion. In practice mailbox quotas top out at
	// O(GB), so the clamp is purely defensive.
	quotaMB := 0
	if qb := e.GetQuotaBytes(); qb > 0 {
		mb := qb / (1024 * 1024)
		if mb > math.MaxInt32 {
			mb = math.MaxInt32
		}
		quotaMB = int(mb) // #nosec G115 -- value clamped to MaxInt32 above
	}
	return &models.EmailAccount{
		AccountID:         accountID,
		DomainID:          domainID,
		LocalPart:         strings.ToLower(local),
		PasswordHash:      e.GetPasswordHash(),
		QuotaMB:           quotaMB,
		Status:            models.EmailStatusActive,
		LoginSuspended:    e.GetLoginSuspended(),
		IncomingSuspended: e.GetIncomingSuspended(),
		OutgoingSuspended: e.GetOutgoingSuspended(),
	}
}

func (h *Handler) adoptEmail(ctx context.Context, nodeID, accountID uuid.UUID, req adoptOrphanRequest) (*adoptOutcome, *adoptError) {
	local, parentName, perr := splitEmailAddress(req.ResourceID)
	if perr != nil {
		return nil, adoptErrf(http.StatusBadRequest, "%s", perr.Error())
	}

	parent, aerr := h.adoptMailDomain(ctx, accountID, parentName)
	if aerr != nil {
		return nil, aerr
	}

	resp, gerr := h.applyPusher.GetResource(ctx, nodeID, req.TenantID, "email", req.ResourceID)
	if gerr != nil {
		if isAgentNotFound(gerr) {
			return nil, adoptErrf(http.StatusNotFound, "email_not_found_on_agent")
		}
		return nil, adoptErrf(http.StatusBadGateway, "agent_unreachable: %v", gerr)
	}
	e := resp.GetEmail()
	if e == nil {
		return nil, adoptErrf(http.StatusBadGateway, "agent_returned_wrong_type")
	}

	row := adoptedEmailRow(accountID, parent.ID, local, e)
	if cerr := h.limits.AddEmailAccount(ctx, row); cerr != nil {
		if aerr := adoptionLimitError(cerr); aerr != nil {
			return nil, aerr
		}
		var pqErr *pq.Error
		if errors.As(cerr, &pqErr) && string(pqErr.Code) == pgUniqueViolation {
			return nil, adoptErrf(http.StatusConflict, "email_already_adopted")
		}
		return nil, adoptErrf(http.StatusInternalServerError, "create_email_failed")
	}

	return &adoptOutcome{
		auditMeta: map[string]string{
			"email_id":   row.ID.String(),
			"domain_id":  parent.ID.String(),
			"local_part": local,
			"quota_mb":   fmt.Sprintf("%d", row.QuotaMB),
		},
		response: map[string]interface{}{
			"id":         row.ID,
			"account_id": row.AccountID,
			"domain_id":  row.DomainID,
			"local_part": row.LocalPart,
			"quota_mb":   row.QuotaMB,
			"status":     row.Status,
		},
	}, nil
}

// splitEmailAddress splits "alice@example.com" into ("alice",
// "example.com") under the account API's address rules. The address comes
// from agent state, which may predate those rules, and an adopted row is
// pushed back to the node on the next resync.
func splitEmailAddress(addr string) (local, domain string, err error) {
	local, domain, ok := models.ParseEmailAddress(addr)
	if !ok {
		return "", "", fmt.Errorf("invalid email address: %q", addr)
	}
	return local, domain, nil
}

func splitForwarderSource(source string) (local, domain string, err error) {
	if domain, found := strings.CutPrefix(source, "@"); found && models.ValidEmailDomain(strings.ToLower(domain)) {
		return "", strings.ToLower(domain), nil
	}
	return splitEmailAddress(source)
}

// Mail names are case-insensitive on the node, including when an old panel
// row used a different spelling. Deleted domains cannot be restored by
// adopting one of their mail resources.
func (h *Handler) adoptMailDomain(ctx context.Context, accountID uuid.UUID, name string) (*models.Domain, *adoptError) {
	domains, err := h.domains.ListActiveByMailName(ctx, name)
	if err != nil {
		return nil, adoptErrf(http.StatusInternalServerError, "parent_lookup_failed")
	}
	if len(domains) == 0 {
		return nil, adoptErrf(http.StatusConflict, "parent_domain_not_adopted: %s", name)
	}
	for _, domain := range domains {
		if domain.AccountID != accountID {
			return nil, adoptErrf(http.StatusConflict, "parent_domain_owned_by_account: %s", domain.AccountID)
		}
	}
	return &domains[0], nil
}

// adoptedForwarder validates the forwarder the agent reported for adoption
// and returns its canonical source and destination. The source must be an
// address or catch-all on parentName, the domain the row is adopted under.
func adoptedForwarder(source, destination, parentName string) (string, string, error) {
	local, domain, err := splitForwarderSource(source)
	if err != nil || domain != strings.ToLower(strings.TrimSpace(parentName)) {
		return "", "", fmt.Errorf("invalid_forwarder_source: %q", source)
	}
	if _, _, ok := models.ParseEmailAddress(destination); !ok {
		return "", "", fmt.Errorf("invalid_forwarder_destination: %q", destination)
	}
	return strings.ToLower(local) + "@" + domain, destination, nil
}

// -------------------------------------------------------- email_forwarder

func (h *Handler) adoptEmailForwarder(ctx context.Context, nodeID, accountID uuid.UUID, req adoptOrphanRequest) (*adoptOutcome, *adoptError) {
	source, _, perr := splitForwarderResourceID(req.ResourceID)
	if perr != nil {
		return nil, adoptErrf(http.StatusBadRequest, "%s", perr.Error())
	}
	_, parentName, perr := splitForwarderSource(source)
	if perr != nil {
		return nil, adoptErrf(http.StatusBadRequest, "%s", perr.Error())
	}

	parent, aerr := h.adoptMailDomain(ctx, accountID, parentName)
	if aerr != nil {
		return nil, aerr
	}

	// Confirm the pair still exists on the agent before adopting it.
	resp, gerr := h.applyPusher.GetResource(ctx, nodeID, req.TenantID, "email_forwarder", req.ResourceID)
	if gerr != nil {
		if isAgentNotFound(gerr) {
			return nil, adoptErrf(http.StatusNotFound, "forwarder_not_found_on_agent")
		}
		return nil, adoptErrf(http.StatusBadGateway, "agent_unreachable: %v", gerr)
	}
	f := resp.GetForwarder()
	if f == nil {
		return nil, adoptErrf(http.StatusBadGateway, "agent_returned_wrong_type")
	}
	if f.GetSource()+":"+f.GetDestination() != req.ResourceID {
		return nil, adoptErrf(http.StatusBadGateway, "agent_returned_wrong_resource")
	}

	source, destination, verr := adoptedForwarder(f.GetSource(), f.GetDestination(), parent.Name)
	if verr != nil {
		return nil, adoptErrf(http.StatusUnprocessableEntity, "%s", verr.Error())
	}

	row := &models.EmailForwarder{
		AccountID:   accountID,
		DomainID:    parent.ID,
		Source:      source,
		Destination: destination,
	}
	if cerr := h.limits.AddEmailForwarder(ctx, row); cerr != nil {
		if aerr := adoptionLimitError(cerr); aerr != nil {
			return nil, aerr
		}
		var pqErr *pq.Error
		if errors.As(cerr, &pqErr) && string(pqErr.Code) == pgUniqueViolation {
			return nil, adoptErrf(http.StatusConflict, "forwarder_already_adopted")
		}
		return nil, adoptErrf(http.StatusInternalServerError, "create_forwarder_failed")
	}

	return &adoptOutcome{
		auditMeta: map[string]string{
			"forwarder_id": row.ID.String(),
			"domain_id":    parent.ID.String(),
			"destination":  row.Destination,
		},
		response: map[string]interface{}{
			"id":          row.ID,
			"account_id":  row.AccountID,
			"domain_id":   row.DomainID,
			"source":      row.Source,
			"destination": row.Destination,
		},
	}, nil
}

func adoptionLimitError(err error) *adoptError {
	var limitErr *service.LimitError
	if errors.As(err, &limitErr) {
		return adoptErrf(http.StatusForbidden, "%s", limitErr.Error())
	}
	if errors.Is(err, service.ErrLimitGuard) {
		return adoptErrf(http.StatusInternalServerError, "limit_check_failed")
	}
	return nil
}
