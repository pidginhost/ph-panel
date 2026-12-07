package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// HandleFileCapabilities reports features supported by the current session's
// storage adapter so the SPA does not offer actions that will always fail.
func HandleFileCapabilities(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}
	_, directoryUsage := a.(adapter.DirectoryUsager)
	appsdk.WriteJSON(w, http.StatusOK, map[string]bool{"directory_usage": directoryUsage})
}

// HandleDirectoryUsage handles GET /api/files/directory-usage?path=...
// It returns a one-level, largest-first disk-usage breakdown of the
// directory so the SPA can render a drill-down explorer. Only the
// agent-backed adapter supports it; other adapters get 501.
func HandleDirectoryUsage(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}
	usager, ok := a.(adapter.DirectoryUsager)
	if !ok {
		appsdk.WriteError(w, http.StatusNotImplemented, "directory_usage_unsupported")
		return
	}

	dirPath := normalizePath(r.URL.Query().Get("path"))
	entries, err := usager.DirectoryUsage(r.Context(), dirPath)
	if err != nil {
		if errors.Is(err, adapter.ErrPanelUnauthorized) {
			writeAdapterError(w, err)
			return
		}
		slog.ErrorContext(r.Context(), "directory usage scan failed", "error", err)
		appsdk.WriteError(w, http.StatusInternalServerError, "directory_usage_failed")
		return
	}
	if entries == nil {
		entries = []adapter.DirUsageEntry{}
	}
	appsdk.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
}
