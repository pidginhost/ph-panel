package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

var panelMailQueueIDPattern = regexp.MustCompile(`^[A-F0-9]{5,64}$`)

type manageMailQueueRequest struct {
	NodeID  uuid.UUID `json:"node_id"`
	QueueID string    `json:"queue_id"`
	Action  string    `json:"action"`
}

type learnQueuedMailRequest struct {
	NodeID     uuid.UUID `json:"node_id"`
	QueueID    string    `json:"queue_id"`
	LearnAs    string    `json:"learn_as"`
	LearnClass string    `json:"learn_class"`
}

type mailActionResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Stdout  string `json:"stdout"`
	Stderr  string `json:"stderr"`
}

// ManageMailQueue proxies a single-message Postfix queue action to
// the owning node. The route is mounted under admin NodeGate and
// also validates node_id here so direct handler calls stay safe.
func (h *Handler) ManageMailQueue(w http.ResponseWriter, r *http.Request) {
	var req manageMailQueueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	queueID, ok := normalizePanelMailQueueID(req.QueueID)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_queue_id")
		return
	}
	action, err := mailQueueActionProto(req.Action)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	client, closeFn, statusCode, errCode := h.mailClientForNode(r.Context(), req.NodeID)
	if errCode != "" {
		httputil.RespondError(w, statusCode, errCode)
		return
	}
	defer closeFn()

	res, err := client.ManageMailQueue(r.Context(), &agentv1.ManageMailQueueRequest{
		QueueId: queueID,
		Action:  action,
	})
	if err != nil {
		h.respondMailRPCError(w, err)
		return
	}
	if h.audit != nil {
		h.audit.Log(r, models.AuditUpdate, "mail_queue", queueID, map[string]string{
			"node_id": req.NodeID.String(),
			"action":  strings.ToLower(strings.TrimSpace(req.Action)),
		})
	}
	httputil.RespondJSON(w, http.StatusOK, mailActionResultResponse(res))
}

// LearnQueuedMail sends one queued message to rspamd learn_spam /
// learn_ham on the node that owns the sampled queue entry.
func (h *Handler) LearnQueuedMail(w http.ResponseWriter, r *http.Request) {
	var req learnQueuedMailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	queueID, ok := normalizePanelMailQueueID(req.QueueID)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_queue_id")
		return
	}
	learnClass, err := rspamdLearnClassProto(firstNonEmpty(req.LearnAs, req.LearnClass))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	client, closeFn, statusCode, errCode := h.mailClientForNode(r.Context(), req.NodeID)
	if errCode != "" {
		httputil.RespondError(w, statusCode, errCode)
		return
	}
	defer closeFn()

	res, err := client.LearnQueuedMessage(r.Context(), &agentv1.LearnQueuedMessageRequest{
		QueueId:    queueID,
		LearnClass: learnClass,
	})
	if err != nil {
		h.respondMailRPCError(w, err)
		return
	}
	if h.audit != nil {
		h.audit.Log(r, models.AuditUpdate, "mail_queue", queueID, map[string]string{
			"node_id":   req.NodeID.String(),
			"learn_as":  strings.ToLower(strings.TrimSpace(firstNonEmpty(req.LearnAs, req.LearnClass))),
			"operation": "learn",
		})
	}
	httputil.RespondJSON(w, http.StatusOK, mailActionResultResponse(res))
}

func (h *Handler) mailClientForNode(ctx context.Context, nodeID uuid.UUID) (agentv1.MailServiceClient, func(), int, string) {
	if nodeID == uuid.Nil {
		return nil, nil, http.StatusBadRequest, "missing_node_id"
	}
	if h.nodes == nil {
		return nil, nil, http.StatusServiceUnavailable, "nodes_not_configured"
	}
	node, err := h.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, "node_lookup_failed"
	}
	if node == nil {
		return nil, nil, http.StatusNotFound, "node_not_found"
	}
	if strings.TrimSpace(node.AgentURL) == "" {
		return nil, nil, http.StatusServiceUnavailable, "agent_url_missing"
	}
	var cli *agentclient.Client
	if h.agentDialTLS != nil {
		cli, err = agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: h.agentDialTLS.ForNode(node.ID.String())})
	} else {
		cli, err = agentclient.Dial(node.AgentURL, agentclient.DialOptions{Insecure: true})
	}
	if err != nil {
		return nil, nil, http.StatusBadGateway, "agent_dial_failed: " + err.Error()
	}
	return cli.Mail(), func() { _ = cli.Close() }, 0, ""
}

func (h *Handler) respondMailRPCError(w http.ResponseWriter, err error) {
	if status.Code(err) == codes.InvalidArgument {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	httputil.RespondError(w, http.StatusBadGateway, err.Error())
}

func mailActionResultResponse(res *agentv1.MailActionResult) mailActionResponse {
	if res == nil {
		return mailActionResponse{}
	}
	return mailActionResponse{
		Success: res.GetSuccess(),
		Message: res.GetMessage(),
		Stdout:  res.GetStdout(),
		Stderr:  res.GetStderr(),
	}
}

func mailQueueActionProto(action string) (agentv1.MailQueueAction, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "hold":
		return agentv1.MailQueueAction_MAIL_QUEUE_ACTION_HOLD, nil
	case "release":
		return agentv1.MailQueueAction_MAIL_QUEUE_ACTION_RELEASE, nil
	case "delete":
		return agentv1.MailQueueAction_MAIL_QUEUE_ACTION_DELETE, nil
	case "requeue":
		return agentv1.MailQueueAction_MAIL_QUEUE_ACTION_REQUEUE, nil
	default:
		return agentv1.MailQueueAction_MAIL_QUEUE_ACTION_UNSPECIFIED, errors.New("invalid_action")
	}
}

func rspamdLearnClassProto(class string) (agentv1.RspamdLearnClass, error) {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "spam":
		return agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_SPAM, nil
	case "ham":
		return agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_HAM, nil
	default:
		return agentv1.RspamdLearnClass_RSPAMD_LEARN_CLASS_UNSPECIFIED, errors.New("invalid_learn_class")
	}
}

func normalizePanelMailQueueID(raw string) (string, bool) {
	queueID := strings.ToUpper(strings.TrimSpace(raw))
	return queueID, panelMailQueueIDPattern.MatchString(queueID)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
