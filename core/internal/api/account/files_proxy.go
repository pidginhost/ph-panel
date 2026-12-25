package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

// Files-proxy endpoints — the file-manager service runs on the panel
// VM and dials these to perform per-tenant file ops. Each handler
// resolves the caller's account, looks up the node it lives on, and
// forwards to the agent's FileService gRPC over the existing mTLS
// channel (see service.ApplyChangePusher.FilesClient).
//
// All endpoints are tenant-scoped: the JWT in the Authorization
// header is the panel-issued account token, so the caller can only
// touch their own files. The agent enforces the boundary again by
// rooting every operation under the tenant's home dir — the panel
// trusts but verifies.

// resolveTenantNode returns the node id + tenant username for the
// authenticated account, or writes a 4xx error to w. The agent
// expects a tenant_id which is the account UUID; the username is
// only here so future operations that need it (e.g. a per-tenant
// home path) have it without an extra lookup.
func (h *Handler) resolveTenantNode(w http.ResponseWriter, r *http.Request) (nodeID, tenantID, username string, ok bool) {
	accountID := mw.AccountIDFromCtx(r.Context())
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	if account.NodeID == nil {
		httputil.RespondError(w, http.StatusConflict, "account_not_placed_on_node")
		return
	}
	user, _ := h.users.FindByID(r.Context(), account.UserID)
	uname := ""
	if user != nil {
		uname = user.Username
	}
	return account.NodeID.String(), accountID.String(), uname, true
}

// withFilesClient is the common dial+execute helper. Bounds each
// op at 30s — file-manager UI shows a spinner; longer than that and
// the user has already given up.
func (h *Handler) withFilesClient(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, files agentv1.FileServiceClient, tenantID string) error) {
	h.withFilesClientTimeout(w, r, 30*time.Second, fn)
}

func (h *Handler) withFilesClientTimeout(w http.ResponseWriter, r *http.Request, timeout time.Duration, fn func(ctx context.Context, files agentv1.FileServiceClient, tenantID string) error) {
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
	if err := fn(ctx, client.Files(), tenantID); err != nil {
		respondAgentProxyFailed(w, r, err)
		return
	}
}

// AgentFilesList — GET /agent-files/list?path=<path>
func (h *Handler) AgentFilesList(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	offset := queryUint32(r, "offset")
	limit := queryUint32(r, "limit")
	hideHidden := r.URL.Query().Get("hide_hidden") == "true"
	paged := offset > 0 || limit > 0 || hideHidden
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		resp, err := files.Browse(ctx, &agentv1.BrowseRequest{
			TenantId:   tid,
			Path:       path,
			Offset:     offset,
			Limit:      limit,
			HideHidden: hideHidden,
		})
		if err != nil {
			return err
		}
		out := make([]map[string]interface{}, 0, len(resp.Entries))
		for _, e := range resp.Entries {
			out = append(out, entryToMap(e))
		}
		if !paged {
			httputil.RespondJSON(w, http.StatusOK, out)
			return nil
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"entries": out,
			"total":   resp.TotalEntries,
		})
		return nil
	})
}

// AgentFilesStat — GET /agent-files/stat?path=<path>
func (h *Handler) AgentFilesStat(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		resp, err := files.Stat(ctx, &agentv1.StatRequest{TenantId: tid, Path: path})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, entryToMap(resp.Entry))
		return nil
	})
}

// AgentFilesRead — GET /agent-files/read?path=<path>
// Streams the file body back to the client.
func (h *Handler) AgentFilesRead(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	h.withFilesClientTimeout(w, r, fileTransferTimeout, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		stream, err := files.Read(ctx, &agentv1.FileReadRequest{TenantId: tid, Path: path})
		if err != nil {
			return err
		}
		recv := func() ([]byte, error) {
			chunk, err := stream.Recv()
			return chunk.GetData(), err
		}
		first, err := recv()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		sendDownload(w, r, first, err, recv)
		return nil
	})
}

// AgentFilesWrite — POST /agent-files/write?path=<path>
// Body is the raw file bytes.
func (h *Handler) AgentFilesWrite(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	h.withFilesClientTimeout(w, r, fileTransferTimeout, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		stream, err := files.Write(ctx)
		if err != nil {
			return err
		}
		buf := make([]byte, 64*1024)
		first := true
		for {
			n, rerr := r.Body.Read(buf)
			eof := errors.Is(rerr, io.EOF)
			if n > 0 || eof || first {
				chunk := &agentv1.FileChunk{
					TenantId: tid,
					Path:     path,
					Data:     buf[:n],
					Eof:      eof,
				}
				if err := stream.Send(chunk); err != nil {
					return err
				}
				first = false
			}
			if eof {
				break
			}
			if rerr != nil {
				return rerr
			}
		}
		_, err = stream.CloseAndRecv()
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesMkdir — POST /agent-files/mkdir
type mkdirReq struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

func (h *Handler) AgentFilesMkdir(w http.ResponseWriter, r *http.Request) {
	var req mkdirReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.Mkdir(ctx, &agentv1.MkdirRequest{TenantId: tid, Path: req.Path, Mode: req.Mode})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesDelete — POST /agent-files/delete
type pathReq struct {
	Path string `json:"path"`
}

func (h *Handler) AgentFilesDelete(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.Delete(ctx, &agentv1.DeleteRequest{TenantId: tid, Path: req.Path})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesMove — POST /agent-files/move
type srcDstReq struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

func (h *Handler) AgentFilesMove(w http.ResponseWriter, r *http.Request) {
	var req srcDstReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.Move(ctx, &agentv1.MoveRequest{TenantId: tid, Source: req.Source, Destination: req.Destination})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesCopy — POST /agent-files/copy
func (h *Handler) AgentFilesCopy(w http.ResponseWriter, r *http.Request) {
	var req srcDstReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.Copy(ctx, &agentv1.CopyRequest{TenantId: tid, Source: req.Source, Destination: req.Destination})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesChmod — POST /agent-files/chmod
type chmodReq struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

func (h *Handler) AgentFilesChmod(w http.ResponseWriter, r *http.Request) {
	var req chmodReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.Chmod(ctx, &agentv1.ChmodRequest{TenantId: tid, Path: req.Path, Mode: req.Mode})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesSearch — POST /agent-files/search
type fileSearchReq struct {
	Path       string `json:"path"`
	Pattern    string `json:"pattern"`
	MaxResults uint32 `json:"max_results"`
}

func (h *Handler) AgentFilesSearch(w http.ResponseWriter, r *http.Request) {
	var req fileSearchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClient(w, r, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		resp, err := files.Search(ctx, &agentv1.SearchRequest{TenantId: tid, Path: req.Path, Pattern: req.Pattern, MaxResults: req.MaxResults})
		if err != nil {
			return err
		}
		out := make([]map[string]interface{}, 0, len(resp.Entries))
		for _, e := range resp.Entries {
			out = append(out, entryToMap(e))
		}
		httputil.RespondJSON(w, http.StatusOK, out)
		return nil
	})
}

// AgentFilesDirectoryUsage — GET /agent-files/directory-usage?path=<path>
// Proxies to the agent's FileService.DirectoryUsage for a one-level,
// largest-first disk breakdown of a directory the tenant can drill into.
func (h *Handler) AgentFilesDirectoryUsage(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	h.withFilesClientTimeout(w, r, 5*time.Minute, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		out, err := fetchDirectoryUsage(ctx, files, tid, path)
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"entries": out})
		return nil
	})
}

func fetchDirectoryUsage(ctx context.Context, files agentv1.FileServiceClient, tenantID, path string) ([]map[string]interface{}, error) {
	resp, err := files.DirectoryUsage(ctx, &agentv1.DirectoryUsageRequest{TenantId: tenantID, Path: path})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(resp.Entries))
	for _, entry := range resp.Entries {
		out = append(out, map[string]interface{}{
			"name":   entry.GetName(),
			"path":   entry.GetPath(),
			"is_dir": entry.GetIsDir(),
			"size":   entry.GetSize(),
		})
	}
	return out, nil
}

// AgentFilesArchive — POST /agent-files/archive
type fileArchiveReq struct {
	Paths       []string `json:"paths"`
	Destination string   `json:"destination"`
	Format      string   `json:"format"`
}

func (h *Handler) AgentFilesArchive(w http.ResponseWriter, r *http.Request) {
	var req fileArchiveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClientTimeout(w, r, 5*time.Minute, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.CreateArchive(ctx, &agentv1.CreateArchiveRequest{TenantId: tid, Paths: req.Paths, Destination: req.Destination, Format: req.Format})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// AgentFilesExtract — POST /agent-files/extract
type fileExtractReq struct {
	ArchivePath string `json:"archive_path"`
	Destination string `json:"destination"`
}

func (h *Handler) AgentFilesExtract(w http.ResponseWriter, r *http.Request) {
	var req fileExtractReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	h.withFilesClientTimeout(w, r, 5*time.Minute, func(ctx context.Context, files agentv1.FileServiceClient, tid string) error {
		_, err := files.ExtractArchive(ctx, &agentv1.ExtractArchiveRequest{TenantId: tid, ArchivePath: req.ArchivePath, Destination: req.Destination})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{"success": true})
		return nil
	})
}

// entryToMap normalises an agent FileEntry into the JSON shape the
// file-manager AgentAdapter expects (matches the LocalAdapter
// schema: name/path/size/mode/mod_time/is_dir/mime_type).
func entryToMap(e *agentv1.FileEntry) map[string]interface{} {
	path := e.Name
	if e.Path != "" {
		path = e.Path
	}
	m := map[string]interface{}{
		"name":      e.Name,
		"path":      path,
		"size":      e.Size,
		"mode":      e.Mode,
		"is_dir":    e.IsDir,
		"mime_type": "",
	}
	if e.Modified != nil {
		m["mod_time"] = e.Modified.AsTime().Format(time.RFC3339Nano)
	}
	if e.IsDir {
		m["mime_type"] = "inode/directory"
	}
	return m
}

func queryUint32(r *http.Request, name string) uint32 {
	value := r.URL.Query().Get(name)
	if value == "" {
		return 0
	}
	parsed, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(parsed)
}
