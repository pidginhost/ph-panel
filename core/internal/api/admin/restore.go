// Granular restore HTTP surface — backs E4's admin SPA tree picker
// + restore action. The flow is:
//
//  1. SPA loads the snapshot list via GET .../snapshots.
//  2. Operator picks a snapshot; SPA loads the root browse via
//     GET .../snapshots/{snapshot_id}?path=...
//     and expands subdirectories on demand by re-issuing the GET
//     with the new path.
//  3. Operator picks a kind + mode (Staging or Overwrite) and POSTs
//     .../restore. The handler delegates to RestoreService, which
//     validates the path, applies the per-tenant mutex, runs the
//     suspend dance for OVERWRITE mode, and finally calls the
//     agent's RestoreBackupPaths RPC.
package admin

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// restoreSnapshotResp is the SPA-facing shape of a snapshot row.
// We deliberately do NOT pass the agentv1 proto type through —
// downstream proto changes would otherwise leak into the SPA's
// type contract.
type restoreSnapshotResp struct {
	ID   string   `json:"id"`
	Time string   `json:"time,omitempty"`
	Host string   `json:"host,omitempty"`
	Tags []string `json:"tags,omitempty"`
}

type restoreSnapshotsResp struct {
	Snapshots []restoreSnapshotResp `json:"snapshots"`
}

type restoreEntryResp struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime,omitempty"`
	IsDir bool   `json:"is_dir"`
}

type restoreBrowseResp struct {
	Entries []restoreEntryResp `json:"entries"`
}

// restorePathsBody is the inbound shape for POST .../restore. The
// SPA sends the restore_kind + mode as protobuf enum strings (e.g.
// "RESTORE_KIND_MAILDIR_FOLDER") so adding a new enum value on the
// agent does not require a panel rebuild.
type restorePathsBody struct {
	SnapshotID  string   `json:"snapshot_id"`
	Paths       []string `json:"paths"`
	RestoreKind string   `json:"restore_kind"`
	Mode        string   `json:"mode"`
}

type restorePathsResp struct {
	JobID           string `json:"job_id"`
	TenantSuspended bool   `json:"tenant_suspended"`
}

// WithRestore wires the granular restore service. main.go calls this
// after building the handler so the service is available for both
// the admin SPA tree picker and any reseller/account-side surface
// that wraps it later. Nil-safe: omitting it leaves the endpoints
// returning 503.
func (h *Handler) WithRestore(svc *service.RestoreService) *Handler {
	h.restoreSvc = svc
	return h
}

// ListRestoreSnapshots returns the agent's restic snapshot inventory
// for the tenant. Backs the admin SPA's date-selector dropdown.
func (h *Handler) ListRestoreSnapshots(w http.ResponseWriter, r *http.Request) {
	if h.restoreSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "restore_service_disabled")
		return
	}
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	resp, err := h.restoreSvc.ListSnapshots(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, service.ErrInvalidRestorePath) {
			httputil.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "list_snapshots_failed: "+err.Error())
		return
	}
	out := restoreSnapshotsResp{Snapshots: make([]restoreSnapshotResp, 0)}
	if resp != nil {
		for _, s := range resp.GetSnapshots() {
			row := restoreSnapshotResp{
				ID:   s.GetId(),
				Host: s.GetHost(),
				Tags: append([]string(nil), s.GetTags()...),
			}
			if t := s.GetTime(); t != nil {
				row.Time = t.AsTime().UTC().Format("2006-01-02T15:04:05Z")
			}
			out.Snapshots = append(out.Snapshots, row)
		}
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// BrowseRestoreSnapshot returns the in-snapshot directory listing
// at the given path. Empty / missing path = snapshot root. Backs
// the admin SPA's tree expander.
func (h *Handler) BrowseRestoreSnapshot(w http.ResponseWriter, r *http.Request) {
	if h.restoreSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "restore_service_disabled")
		return
	}
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	snapshotID := chi.URLParam(r, "snapshot_id")
	if snapshotID == "" {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_snapshot_id")
		return
	}
	p := r.URL.Query().Get("path")
	resp, err := h.restoreSvc.Browse(r.Context(), accountID, snapshotID, p)
	if err != nil {
		if errors.Is(err, service.ErrInvalidRestorePath) {
			httputil.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "browse_snapshot_failed: "+err.Error())
		return
	}
	out := restoreBrowseResp{Entries: make([]restoreEntryResp, 0)}
	if resp != nil {
		for _, e := range resp.GetEntries() {
			row := restoreEntryResp{
				Path:  e.GetPath(),
				Size:  e.GetSize(),
				IsDir: e.GetIsDir(),
			}
			if t := e.GetMtime(); t != nil {
				row.Mtime = t.AsTime().UTC().Format("2006-01-02T15:04:05Z")
			}
			out.Entries = append(out.Entries, row)
		}
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// RestoreBackupPaths submits a granular restore job. The handler
// only translates JSON; the service runs the per-tenant mutex,
// suspend dance, and agent RPC.
//
// Overwrite mode side effect: on success the tenant is left in
// status=suspended (panel-side) and the agent has been notified.
// The operator must explicitly resume via the existing
// /accounts/{id}/activate endpoint after verifying the restore.
// The response's tenant_suspended boolean reports whether THIS
// call performed the suspend (false if the account was already
// suspended), letting the SPA show a precise toast.
func (h *Handler) RestoreBackupPaths(w http.ResponseWriter, r *http.Request) {
	if h.restoreSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "restore_service_disabled")
		return
	}
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	var body restorePathsBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	kind, ok := agentv1.RestoreKind_value[body.RestoreKind]
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_restore_kind")
		return
	}
	mode, ok := agentv1.RestoreMode_value[body.Mode]
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_restore_mode")
		return
	}
	res, err := h.restoreSvc.Restore(r.Context(), accountID, service.RestorePathsRequest{
		SnapshotID:  body.SnapshotID,
		Paths:       body.Paths,
		RestoreKind: agentv1.RestoreKind(kind),
		Mode:        agentv1.RestoreMode(mode),
	})
	if err != nil {
		if errors.Is(err, service.ErrInvalidRestorePath) {
			httputil.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, "restore_failed: "+err.Error())
		return
	}
	if h.audit != nil {
		// Audit overwrite specifically; staging is reversible and
		// recoverable so it's less noisy in the audit feed.
		action := "restore_staging"
		if agentv1.RestoreMode(mode) == agentv1.RestoreMode_RESTORE_MODE_OVERWRITE {
			action = "restore_overwrite"
		}
		h.audit.Log(r, models.AuditUpdate, action, accountID.String(), map[string]string{
			"snapshot_id":   body.SnapshotID,
			"restore_kind":  body.RestoreKind,
			"mode":          body.Mode,
			"job_id":        res.JobID,
			"panel_suspend": boolStr(res.TenantSuspended),
			"path_count":    itoa(len(body.Paths)),
			"first_path":    firstOrEmpty(body.Paths),
		})
	}
	httputil.RespondJSON(w, http.StatusOK, restorePathsResp{
		JobID:           res.JobID,
		TenantSuspended: res.TenantSuspended,
	})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func itoa(n int) string {
	// minimal stdlib-free int-to-string to avoid pulling strconv
	// into the file for a single call; strconv is already in the
	// admin package via other handlers, but keeping local helpers
	// next to where they're used.
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func firstOrEmpty(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}
