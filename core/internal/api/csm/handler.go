package csm

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const maxCSMBodyBytes = 1 << 20

type Store interface {
	FindAgentSecrets(ctx context.Context, nodeID uuid.UUID) (*models.CSMAgentSecrets, error)
	FindAgentSecretsByHostname(ctx context.Context, hostname string) (*models.CSMAgentSecrets, error)
	ResolveFindingAccount(ctx context.Context, nodeID uuid.UUID, usernames []string, domain string) (*uuid.UUID, error)
	UpsertFinding(ctx context.Context, f *models.CSMFinding) (bool, error)
	InsertVerdict(ctx context.Context, v *models.CSMVerdict) error
	FleetNodeByAddress(ctx context.Context, addr netip.Addr) (string, bool, error)
}

type Handler struct {
	store  Store
	events *service.EventDispatcher
	now    func() time.Time
}

func NewHandler(store Store) *Handler {
	return &Handler{store: store, now: time.Now}
}

func (h *Handler) WithEvents(events *service.EventDispatcher) *Handler {
	h.events = events
	return h
}

func (h *Handler) Routes(r chi.Router) {
	r.Post("/findings", h.HandleFinding)
	r.Post("/agents/{nodeID}/findings", h.HandleFinding)
	r.Post("/agents/{nodeID}/verdict", h.HandleVerdict)
}

func (h *Handler) HandleFinding(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	nodeID, ok := pathNodeID(r)
	if !ok {
		respondInvalidNodeID(w)
		return
	}
	body, err := readBody(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "request_body_too_large")
		return
	}
	payload, err := decodeFindingEnvelope(body)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	secrets, err := h.findSecretsForFinding(r.Context(), r, nodeID, payload)
	if err != nil {
		h.respondAuthLookupError(w, err)
		return
	}
	if !verifySignature(r.Header.Get("X-CSM-Signature"), body, secrets.WebhookHMAC) {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_signature")
		return
	}

	nodeID = secrets.NodeID
	finding := payload.toModel(nodeID, h.now())
	finding.AccountID, err = h.store.ResolveFindingAccount(r.Context(), nodeID,
		payload.Finding.usernames(), domainname.LookupNames([]string{finding.Domain})[0])
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "resolve_account_failed")
		return
	}
	inserted, err := h.store.UpsertFinding(r.Context(), finding)
	if err != nil {
		if errors.Is(err, repo.ErrCSMSecretsNotFound) {
			h.respondAuthLookupError(w, err)
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "persist_finding_failed")
		return
	}
	if inserted && finding.AccountID != nil && h.events != nil {
		h.events.Emit(r.Context(), service.Event{Type: service.EventSecurityFinding, AccountID: *finding.AccountID})
	}

	httputil.RespondJSON(w, http.StatusAccepted, map[string]interface{}{
		"id":       finding.ID.String(),
		"inserted": inserted,
	})
}

// HandleVerdict answers CSM's verdict callback (CSM's
// docs/src/verdict-callback-contract.md). CSM asks before each automatic
// block and blocks on any reply it cannot trust: an error status, a bad
// signature, a nonce or timestamp mismatch. So every refusal here is a 4xx
// or 5xx and never an unsigned "allow".
func (h *Handler) HandleVerdict(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	nodeID, ok := pathNodeID(r)
	if !ok || nodeID == uuid.Nil {
		respondInvalidNodeID(w)
		return
	}
	body, err := readBody(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "request_body_too_large")
		return
	}
	secrets, err := h.store.FindAgentSecrets(r.Context(), nodeID)
	if err != nil {
		h.respondAuthLookupError(w, err)
		return
	}
	if !verifySignature(r.Header.Get("X-CSM-Signature"), body, secrets.VerdictHMAC) {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_signature")
		return
	}

	var req verdictRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	req.IP = strings.TrimSpace(req.IP)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.IP == "" || req.Reason == "" {
		httputil.RespondError(w, http.StatusBadRequest, "ip_and_reason_required")
		return
	}
	addr, err := netip.ParseAddr(req.IP)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip")
		return
	}
	addr = addr.Unmap()
	if !verdictNonceRE.MatchString(req.Nonce) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_nonce")
		return
	}
	now := h.now()
	if req.Timestamp == 0 || now.Sub(time.Unix(req.Timestamp, 0)).Abs() > verdictMaxSkew {
		httputil.RespondError(w, http.StatusBadRequest, "timestamp_out_of_window")
		return
	}

	// The panel's own address is in every node's CSM infra_ips, so CSM never
	// asks about it. Another node of the fleet is the one address the panel
	// knows CSM must not block. An address maps to no tenant, so tenant_id
	// stays empty rather than guessed.
	resp := verdictResponse{Verdict: "block", Nonce: req.Nonce}
	name, isNode, err := h.store.FleetNodeByAddress(r.Context(), addr)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "fleet_lookup_failed")
		return
	}
	if isNode {
		resp.Verdict = "allow"
		resp.Note = "address of fleet node " + name
	}

	row := &models.CSMVerdict{
		NodeID:   nodeID,
		IP:       addr.String(),
		Reason:   req.Reason,
		Severity: strings.TrimSpace(req.Severity),
		Source:   strings.TrimSpace(req.Source),
		Verdict:  resp.Verdict,
		TenantID: resp.TenantID,
		Note:     resp.Note,
		Nonce:    req.Nonce,
		Payload:  append([]byte(nil), body...),
	}
	if err := h.store.InsertVerdict(r.Context(), row); err != nil {
		if errors.Is(err, repo.ErrCSMSecretsNotFound) {
			h.respondAuthLookupError(w, err)
			return
		}
		if errors.Is(err, repo.ErrCSMVerdictReplay) {
			httputil.RespondError(w, http.StatusConflict, "nonce_replayed")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "persist_verdict_failed")
		return
	}

	resp.Timestamp = now.Unix()
	out, err := json.Marshal(resp)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "encode_verdict_failed")
		return
	}
	// CSM verifies the signature over the exact bytes it reads, so the body
	// is written raw rather than through the API envelope.
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(secrets.VerdictHMAC)))
	_, _ = mac.Write(out)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-CSM-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// findSecretsForFinding finds the reporting node's secrets by the node id in
// the path, or on the legacy route by hostname.
func (h *Handler) findSecretsForFinding(ctx context.Context, r *http.Request, nodeID uuid.UUID, payload findingEnvelope) (*models.CSMAgentSecrets, error) {
	if nodeID != uuid.Nil {
		return h.store.FindAgentSecrets(ctx, nodeID)
	}
	hostname := strings.TrimSpace(r.Header.Get("X-CSM-Hostname"))
	if hostname == "" {
		hostname = payload.Hostname
	}
	return h.store.FindAgentSecretsByHostname(ctx, hostname)
}

// pathNodeID reads the node id of the node-id routes. It returns uuid.Nil
// and true on the legacy route, which has none, and false when the path
// carries something that is not a nonzero UUID.
func pathNodeID(r *http.Request) (uuid.UUID, bool) {
	raw := chi.URLParam(r, "nodeID")
	if raw == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(strings.TrimSpace(raw))
	return id, err == nil && id != uuid.Nil
}

// respondInvalidNodeID answers a malformed or zero path node id. It is a
// routing or configuration error, not a bad finding: CSM quarantines what
// the panel refuses with 400, 413 or 422, so this is a 404 and CSM keeps
// the finding queued until the URL is fixed.
func respondInvalidNodeID(w http.ResponseWriter) {
	httputil.RespondError(w, http.StatusNotFound, "invalid_node_id")
}

func (h *Handler) respondAuthLookupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repo.ErrCSMSecretsNotFound):
		httputil.RespondError(w, http.StatusUnauthorized, "unknown_csm_agent")
	case errors.Is(err, repo.ErrCSMHostnameAmbiguous):
		httputil.RespondError(w, http.StatusConflict, "ambiguous_hostname")
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "csm_secret_lookup_failed")
	}
}

func (h *Handler) available(w http.ResponseWriter) bool {
	if h.store == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "csm_not_configured")
		return false
	}
	return true
}

type findingEnvelope struct {
	Hostname   string          `json:"hostname"`
	Version    string          `json:"version"`
	Timestamp  time.Time       `json:"timestamp"`
	Finding    findingPayload  `json:"finding"`
	RawFinding json.RawMessage `json:"-"`
}

type findingPayload struct {
	Severity    int       `json:"severity"`
	Check       string    `json:"check"`
	Message     string    `json:"message"`
	Details     string    `json:"details"`
	DedupKey    string    `json:"dedup_key"`
	CIDRs       []string  `json:"cidrs"`
	FilePath    string    `json:"file_path"`
	ProcessInfo string    `json:"process_info"`
	PID         int       `json:"pid"`
	Path        string    `json:"path"`
	MsgIDs      []string  `json:"msg_ids"`
	ScriptKey   string    `json:"script_key"`
	SourceIP    string    `json:"source_ip"`
	CPUser      string    `json:"cp_user"`
	TenantID    string    `json:"tenant_id"`
	Domain      string    `json:"domain"`
	Mailbox     string    `json:"mailbox"`
	Timestamp   time.Time `json:"timestamp"`
}

func decodeFindingEnvelope(body []byte) (findingEnvelope, error) {
	var raw struct {
		Hostname  string          `json:"hostname"`
		Version   string          `json:"version"`
		Timestamp time.Time       `json:"timestamp"`
		Finding   json.RawMessage `json:"finding"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return findingEnvelope{}, err
	}
	if len(raw.Finding) == 0 || bytes.Equal(raw.Finding, []byte("null")) {
		return findingEnvelope{}, errors.New("missing finding")
	}
	var f findingPayload
	if err := json.Unmarshal(raw.Finding, &f); err != nil {
		return findingEnvelope{}, err
	}
	if strings.TrimSpace(f.Check) == "" {
		return findingEnvelope{}, errors.New("missing finding check")
	}
	return findingEnvelope{
		Hostname:   strings.TrimSpace(raw.Hostname),
		Version:    strings.TrimSpace(raw.Version),
		Timestamp:  raw.Timestamp,
		Finding:    f,
		RawFinding: append([]byte(nil), raw.Finding...),
	}, nil
}

func (e findingEnvelope) toModel(nodeID uuid.UUID, now time.Time) *models.CSMFinding {
	occurred := e.Finding.Timestamp
	if occurred.IsZero() {
		occurred = e.Timestamp
	}
	if occurred.IsZero() {
		occurred = now.UTC()
	}
	return &models.CSMFinding{
		NodeID:          nodeID,
		RemoteFindingID: remoteFindingID(findingIdentity(e.Finding)),
		Hostname:        e.Hostname,
		Check:           strings.TrimSpace(e.Finding.Check),
		Severity:        e.Finding.Severity,
		Message:         strings.TrimSpace(e.Finding.Message),
		Details:         strings.TrimSpace(e.Finding.Details),
		SourceIP:        strings.TrimSpace(e.Finding.SourceIP),
		Attacker:        attackerAddress(e.Finding),
		TenantID:        strings.TrimSpace(e.Finding.TenantID),
		Domain:          strings.TrimSpace(e.Finding.Domain),
		Mailbox:         strings.TrimSpace(e.Finding.Mailbox),
		Payload:         e.RawFinding,
		OccurredAt:      occurred.UTC(),
	}
}

// verdictMaxSkew is CSM's own bound on the reply timestamp, applied to the
// request too: older requests are replays, not late arrivals, since CSM
// gives up on the callback after at most 30 seconds.
const verdictMaxSkew = 5 * time.Minute

// verdictNonceRE accepts CSM's nonce, 128 random bits in hex, with room
// for a longer one.
var verdictNonceRE = regexp.MustCompile(`^[0-9a-f]{32,128}$`)

type verdictRequest struct {
	IP        string `json:"ip"`
	Reason    string `json:"reason"`
	Severity  string `json:"severity"`
	Source    string `json:"source"`
	Nonce     string `json:"nonce"`
	Timestamp int64  `json:"timestamp"`
}

// verdictResponse is CSM's verdict.Response. nonce echoes the request and
// timestamp is when the panel answered; CSM rejects a reply without either.
type verdictResponse struct {
	Verdict   string `json:"verdict"`
	TenantID  string `json:"tenant_id,omitempty"`
	Note      string `json:"note,omitempty"`
	Nonce     string `json:"nonce"`
	Timestamp int64  `json:"timestamp"`
}

func readBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCSMBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxCSMBodyBytes {
		return nil, fmt.Errorf("body exceeds %d bytes", maxCSMBodyBytes)
	}
	return body, nil
}

func verifySignature(header string, body []byte, secret string) bool {
	header = strings.TrimSpace(header)
	secret = strings.TrimSpace(secret)
	if header == "" || secret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	want := mac.Sum(nil)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// usernames are the hosting usernames CSM attributed the finding to, in
// the order the panel trusts them: tenant_id, then cp_user.
func (f findingPayload) usernames() []string {
	out := []string{}
	for _, name := range []string{f.TenantID, f.CPUser} {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
