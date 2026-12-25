package api

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// writeAdapterError maps a storage adapter error to an HTTP response. The
// panel access token in an agent session expires long before the session
// does; the SPA relaunches through the panel only on 401, and the upstream
// text is not echoed.
func writeAdapterError(w http.ResponseWriter, err error) {
	if errors.Is(err, adapter.ErrPanelUnauthorized) {
		appsdk.WriteError(w, http.StatusUnauthorized, "session_expired")
		return
	}
	if errors.Is(err, adapter.ErrExists) {
		appsdk.WriteError(w, http.StatusConflict, "already_exists")
		return
	}
	appsdk.WriteError(w, http.StatusInternalServerError, err.Error())
}

// ---- GET handlers ----

// HandleList handles GET /api/files/list?path=...&hidden=true|false
// Returns a JSON array of FileInfo.
func HandleList(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	dirPath := normalizePath(r.URL.Query().Get("path"))
	showHidden := r.URL.Query().Get("hidden") == "true"

	files, err := a.List(r.Context(), dirPath, showHidden)
	if err != nil {
		writeAdapterError(w, err)
		return
	}

	// Always return an array, never null.
	if files == nil {
		files = []adapter.FileInfo{}
	}

	appsdk.WriteJSON(w, http.StatusOK, files)
}

// HandleStat handles GET /api/files/stat?path=...
// Returns a single FileInfo object.
func HandleStat(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	filePath := normalizePath(r.URL.Query().Get("path"))
	if filePath == "." && r.URL.Query().Get("path") == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_required")
		return
	}

	info, err := a.Stat(r.Context(), filePath)
	if err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, info)
}

// maxReadBytes caps a file opened for preview or editing. The handler holds
// the whole file in memory and sends it again JSON or base64 encoded, in a
// process every tenant shares. Base64 editor saves fit the request body cap.
const maxReadBytes = 16 << 20

// fileContentResponse matches the frontend FileContent interface.
type fileContentResponse struct {
	Content  string `json:"content"`
	IsBinary bool   `json:"is_binary"`
	Size     int64  `json:"size"`
}

// HandleRead handles GET /api/files/read?path=...
// Returns { content, is_binary, size }.
// Files that are not UTF-8 text are base64-encoded; text is returned as-is.
func HandleRead(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	filePath := normalizePath(r.URL.Query().Get("path"))
	if filePath == "." && r.URL.Query().Get("path") == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_required")
		return
	}

	// Refuse a large file before transferring any of it.
	info, err := a.Stat(r.Context(), filePath)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	if info.Size > maxReadBytes {
		appsdk.WriteError(w, http.StatusRequestEntityTooLarge, "file_too_large")
		return
	}

	rc, err := a.Read(r.Context(), filePath)
	if err != nil {
		writeAdapterError(w, err)
		return
	}
	defer rc.Close() //nolint:errcheck

	// The file can grow between Stat and Read, so the read is bounded too.
	data, err := io.ReadAll(io.LimitReader(rc, maxReadBytes+1))
	if err != nil {
		appsdk.WriteError(w, http.StatusInternalServerError, fmt.Sprintf("read file: %v", err))
		return
	}
	if len(data) > maxReadBytes {
		appsdk.WriteError(w, http.StatusRequestEntityTooLarge, "file_too_large")
		return
	}

	isBinary := detectBinary(data) || !utf8.Valid(data)

	resp := fileContentResponse{
		Size:     int64(len(data)),
		IsBinary: isBinary,
	}
	if isBinary {
		resp.Content = base64.StdEncoding.EncodeToString(data)
	} else {
		resp.Content = string(data)
	}

	appsdk.WriteJSON(w, http.StatusOK, resp)
}

// HandleSearch handles GET /api/files/search?path=...&q=...
// Returns a JSON array of FileInfo.
func HandleSearch(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	basePath := normalizePath(r.URL.Query().Get("path"))

	pattern := r.URL.Query().Get("q")
	if pattern == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "search_pattern_required")
		return
	}

	files, err := a.Search(r.Context(), basePath, pattern)
	if err != nil {
		writeAdapterError(w, err)
		return
	}

	if files == nil {
		files = []adapter.FileInfo{}
	}

	appsdk.WriteJSON(w, http.StatusOK, files)
}

// ---- POST handlers ----

// HandleWrite handles POST /api/files/write
// Body: { "path": "...", "content": "...", "create": false }
// With create set, a path that is already in use answers 409 already_exists.
func HandleWrite(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path     string `json:"path"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Create   bool   `json:"create"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.Path == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_required")
		return
	}

	var reader io.Reader
	switch req.Encoding {
	case "":
		reader = strings.NewReader(req.Content)
	case "base64":
		// Validate all encoded content before opening the destination for write.
		data, err := base64.StdEncoding.DecodeString(req.Content)
		if err != nil {
			appsdk.WriteError(w, http.StatusBadRequest, "invalid_request_body")
			return
		}
		reader = bytes.NewReader(data)
	default:
		appsdk.WriteError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	target := normalizePath(req.Path)
	if req.Create {
		if err := adapter.RequireFree(r.Context(), a, target); err != nil {
			writeAdapterError(w, err)
			return
		}
	}
	if err := a.Write(r.Context(), target, reader, 0o644); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleMkdir handles POST /api/files/mkdir
// Body: { "path": "..." }
func HandleMkdir(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path string `json:"path"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.Path == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_required")
		return
	}

	if err := a.Mkdir(r.Context(), normalizePath(req.Path), 0o755); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleDelete handles POST /api/files/delete
// Body: { "path": "..." } for single, or { "paths": ["..."] } for bulk.
func HandleDelete(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}

	// Collect all paths to delete.
	var targets []string
	if len(req.Paths) > 0 {
		targets = req.Paths
	} else if req.Path != "" {
		targets = []string{req.Path}
	} else {
		appsdk.WriteError(w, http.StatusBadRequest, "path_or_paths_required")
		return
	}

	for _, p := range targets {
		if err := a.Delete(r.Context(), normalizePath(p)); err != nil {
			writeAdapterError(w, fmt.Errorf("delete %q: %w", p, err))
			return
		}
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleMove handles POST /api/files/move
// Body: { "from": "...", "to": "..." }
func HandleMove(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.From == "" || req.To == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "from_and_to_required")
		return
	}

	if err := adapter.MoveToFree(r.Context(), a, normalizePath(req.From), normalizePath(req.To)); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleCopy handles POST /api/files/copy
// Body: { "from": "...", "to": "..." }
func HandleCopy(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.From == "" || req.To == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "from_and_to_required")
		return
	}

	target := normalizePath(req.To)
	if err := adapter.RequireFree(r.Context(), a, target); err != nil {
		writeAdapterError(w, err)
		return
	}
	if err := a.Copy(r.Context(), normalizePath(req.From), target); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleRename handles POST /api/files/rename
// Body: { "path": "...", "name": "..." }
func HandleRename(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.Path == "" || req.Name == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_and_name_required")
		return
	}

	source := normalizePath(req.Path)
	if err := adapter.RequireFree(r.Context(), a, path.Join(path.Dir(source), req.Name)); err != nil {
		writeAdapterError(w, err)
		return
	}
	if err := a.Rename(r.Context(), source, req.Name); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleChmod handles POST /api/files/chmod
// Body: { "path": "...", "mode": "755" }
// The mode is an octal string.
func HandleChmod(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.Path == "" || req.Mode == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_and_mode_required")
		return
	}

	parsed, err := strconv.ParseUint(req.Mode, 8, 32)
	if err != nil {
		appsdk.WriteError(w, http.StatusBadRequest, fmt.Sprintf("invalid octal mode %q: %v", req.Mode, err))
		return
	}

	if err := a.Chmod(r.Context(), normalizePath(req.Path), os.FileMode(parsed)); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleCompress handles POST /api/files/compress
// Body: { "paths": [...], "dest": "...", "format": "zip"|"tar.gz" }
func HandleCompress(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Paths  []string `json:"paths"`
		Dest   string   `json:"dest"`
		Format string   `json:"format"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if len(req.Paths) == 0 {
		appsdk.WriteError(w, http.StatusBadRequest, "paths_required")
		return
	}
	if req.Dest == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "dest_required")
		return
	}
	if req.Format == "" {
		req.Format = "zip"
	}

	normalizedPaths := make([]string, len(req.Paths))
	for i, p := range req.Paths {
		normalizedPaths[i] = normalizePath(p)
	}
	if err := a.Compress(r.Context(), normalizedPaths, normalizePath(req.Dest), req.Format); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// HandleExtract handles POST /api/files/extract
// Body: { "path": "...", "dest": "..." }
func HandleExtract(w http.ResponseWriter, r *http.Request) {
	a := appsdk.AdapterFromCtx[adapter.StorageAdapter](r.Context())
	if a == nil {
		appsdk.WriteError(w, http.StatusInternalServerError, "no_adapter")
		return
	}

	var req struct {
		Path string `json:"path"`
		Dest string `json:"dest"`
	}
	if !appsdk.DecodeJSON(w, r, &req, "invalid_request_body") {
		return
	}
	if req.Path == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "path_required")
		return
	}
	if req.Dest == "" {
		appsdk.WriteError(w, http.StatusBadRequest, "dest_required")
		return
	}

	if err := a.Extract(r.Context(), normalizePath(req.Path), normalizePath(req.Dest)); err != nil {
		writeAdapterError(w, err)
		return
	}

	appsdk.WriteJSON(w, http.StatusOK, map[string]interface{}{})
}

// ---- helpers ----

// normalizePath converts frontend absolute paths to adapter-relative paths.
// The frontend always sends "/" as root, but the LocalAdapter expects "." for
// the root and relative paths for everything else.
func normalizePath(p string) string {
	// The SPA joins the root folder "/" and a name into "//name".
	if p = strings.TrimLeft(p, "/"); p == "" {
		return "."
	}
	return p
}

// detectBinary checks whether data appears to be binary by looking for null
// bytes in the first 512 bytes.
func detectBinary(data []byte) bool {
	check := data
	if len(check) > 512 {
		check = check[:512]
	}
	for _, b := range check {
		if b == 0 {
			return true
		}
	}
	return false
}
