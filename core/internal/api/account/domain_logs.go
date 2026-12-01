package account

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
)

func (h *Handler) TailDomainErrorLog(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	lines := uint32(200)
	if raw := r.URL.Query().Get("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 2000 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_log_line_limit")
			return
		}
		lines = uint32(n) // #nosec G115 -- bounded above
	}
	h.withLogClient(w, r, 15*time.Second, func(ctx context.Context, logs agentv1.LogServiceClient, tenantID string) error {
		stream, err := logs.TailLogs(ctx, &agentv1.TailLogsRequest{
			TenantId: tenantID,
			LogType:  "error",
			Domain:   domain.Name,
			Lines:    lines,
		})
		if err != nil {
			return err
		}
		out := []string{}
		for {
			entry, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			out = append(out, entry.GetLine())
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"domain": domain.Name,
			"lines":  out,
		})
		return nil
	})
}

func (h *Handler) DownloadDomainAccessLog(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	h.withLogClient(w, r, 2*time.Minute, func(ctx context.Context, logs agentv1.LogServiceClient, tenantID string) error {
		stream, err := logs.ReadLog(ctx, &agentv1.ReadLogRequest{
			TenantId: tenantID,
			LogType:  "access",
			Domain:   domain.Name,
		})
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": fmt.Sprintf("%s-access.log", domain.Name),
		}))
		w.WriteHeader(http.StatusOK)
		for {
			chunk, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if len(chunk.GetData()) == 0 {
				continue
			}
			if _, err := w.Write(chunk.GetData()); err != nil {
				return err
			}
		}
	})
}

func (h *Handler) withLogClient(w http.ResponseWriter, r *http.Request, timeout time.Duration, fn func(ctx context.Context, logs agentv1.LogServiceClient, tenantID string) error) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_dialer_not_configured")
		return
	}
	nodeIDStr, tenantID, _, ok := h.resolveTenantNode(w, r)
	if !ok {
		return
	}
	nodeID, err := uuid.Parse(nodeIDStr)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "invalid_node_id")
		return
	}
	client, err := h.applyPusher.FilesClient(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "agent_dial_failed")
		return
	}
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if err := fn(ctx, client.Logs(), tenantID); err != nil {
		respondAgentCallFailed(w, r, err)
		return
	}
}
