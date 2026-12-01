package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/service"
)

type mailboxCleanupRequest struct {
	Action        string `json:"action"`
	Folder        string `json:"folder"`
	OlderThanDays int    `json:"older_than_days"`
}

func (h *Handler) GetMailboxUsage(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	address, ok := h.mailboxAddress(w, r, email)
	if !ok {
		return
	}
	h.withMailClient(w, r, 30*time.Second, func(ctx context.Context, mail agentv1.MailServiceClient, _ string) error {
		resp, err := mail.GetMailboxUsage(ctx, &agentv1.GetMailboxUsageRequest{Address: address})
		if err != nil {
			return err
		}
		_ = h.emails.UpdateUsage(ctx, address, bytesToMB(resp.GetTotalBytes()))
		httputil.RespondJSON(w, http.StatusOK, mailboxUsageMap(resp))
		return nil
	})
}

func (h *Handler) CleanupMailbox(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	address, ok := h.mailboxAddress(w, r, email)
	if !ok {
		return
	}
	var req mailboxCleanupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	action, errCode := mailboxCleanupAction(req)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	folder := strings.TrimSpace(req.Folder)
	if folder == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "mailbox_cleanup_folder_required")
		return
	}
	olderThanDays := uint32(0)
	if action == agentv1.MailboxCleanupAction_MAILBOX_CLEANUP_ACTION_DELETE_OLDER_THAN {
		if req.OlderThanDays < 1 || req.OlderThanDays > 3650 {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_mailbox_cleanup_age")
			return
		}
		olderThanDays = uint32(req.OlderThanDays) // #nosec G115 -- bounded above
	}

	h.withMailClient(w, r, 2*time.Minute, func(ctx context.Context, mail agentv1.MailServiceClient, _ string) error {
		resp, err := mail.CleanupMailbox(ctx, &agentv1.CleanupMailboxRequest{
			Address:       address,
			Action:        action,
			Folder:        folder,
			OlderThanDays: olderThanDays,
		})
		if err != nil {
			return err
		}
		if usage := resp.GetUsage(); usage != nil {
			_ = h.emails.UpdateUsage(ctx, address, bytesToMB(usage.GetTotalBytes()))
		}
		h.events.Emit(r.Context(), serviceEventEmailUpdated(email))
		h.audit.Log(r, models.AuditDelete, "mailbox_messages", email.ID.String(), map[string]string{
			"address": address,
			"folder":  folder,
			"action":  req.Action,
		})
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"success":          resp.GetSuccess(),
			"message":          resp.GetMessage(),
			"removed_messages": resp.GetRemovedMessages(),
			"removed_bytes":    resp.GetRemovedBytes(),
			"usage":            mailboxUsageMap(resp.GetUsage()),
		})
		return nil
	})
}

func mailboxCleanupAction(req mailboxCleanupRequest) (agentv1.MailboxCleanupAction, string) {
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "empty_folder", "empty":
		return agentv1.MailboxCleanupAction_MAILBOX_CLEANUP_ACTION_EMPTY_FOLDER, ""
	case "delete_older_than", "older_than":
		return agentv1.MailboxCleanupAction_MAILBOX_CLEANUP_ACTION_DELETE_OLDER_THAN, ""
	default:
		return agentv1.MailboxCleanupAction_MAILBOX_CLEANUP_ACTION_UNSPECIFIED, "invalid_mailbox_cleanup_action"
	}
}

func mailboxUsageMap(resp *agentv1.MailboxUsageResponse) map[string]interface{} {
	if resp == nil {
		return map[string]interface{}{
			"address":        "",
			"total_bytes":    uint64(0),
			"total_messages": uint64(0),
			"folders":        []map[string]interface{}{},
		}
	}
	folders := make([]map[string]interface{}, 0, len(resp.GetFolders()))
	for _, folder := range resp.GetFolders() {
		folders = append(folders, map[string]interface{}{
			"folder":       folder.GetFolder(),
			"display_name": folder.GetDisplayName(),
			"bytes":        folder.GetBytes(),
			"messages":     folder.GetMessages(),
		})
	}
	return map[string]interface{}{
		"address":        resp.GetAddress(),
		"total_bytes":    resp.GetTotalBytes(),
		"total_messages": resp.GetTotalMessages(),
		"folders":        folders,
	}
}

func bytesToMB(n uint64) int {
	return int((n + 1024*1024 - 1) / (1024 * 1024)) // #nosec G115 -- mailbox byte counts cannot reach values whose MB form overflows int63
}

func serviceEventEmailUpdated(email *models.EmailAccount) service.Event {
	return service.Event{
		Type:      service.EventEmailUpdated,
		AccountID: email.AccountID,
		Email:     email,
	}
}
