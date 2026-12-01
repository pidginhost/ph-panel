package adapter

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// AgentAdapter implements StorageAdapter by forwarding every
// operation to the panel's /api/account/agent-files/... proxy. The
// panel in turn dials the tenant's agent over the existing mTLS
// channel and runs the operation inside the agent's confined
// FileService worker.
//
// All path resolution + tenant-boundary enforcement happens on the
// agent side; this adapter is just an HTTP client wrapping the
// proxy. The operator-level deployment story is "file-manager runs
// on the panel VM, file ops happen on the agent VM" — see #16
// follow-up in the fleet roadmap.
type AgentAdapter struct {
	panelURL string
	token    string
	httpc    *http.Client
}

const agentSearchMaxResults = 1000

// NewAgentAdapter wires up an adapter for one tenant session.
// panelURL is the bootstrap-issued origin (e.g.
// "http://192.0.2.10:7979"); token is the panel-scope JWT
// minted by GetAppSession with the tenant's account_id baked in.
// The adapter holds neither — the panel re-derives both on every
// request from the JWT signature.
func NewAgentAdapter(panelURL, token string) (*AgentAdapter, error) {
	if panelURL == "" {
		return nil, fmt.Errorf("agent adapter: panel_url is required")
	}
	if token == "" {
		return nil, fmt.Errorf("agent adapter: api_token is required")
	}
	return &AgentAdapter{
		panelURL: strings.TrimRight(panelURL, "/"),
		token:    token,
		httpc:    &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

func (a *AgentAdapter) endpoint(op string) string {
	return a.panelURL + "/api/account/agent-files/" + op
}

// ErrPanelUnauthorized reports that the panel rejected the session's access
// token. Core mints that token at launch with a short lifetime, so this is
// the normal end of a web session, not a server fault.
var ErrPanelUnauthorized = errors.New("panel rejected the session token")

type agentHTTPError struct {
	op         string
	statusCode int
	message    string
}

func (e *agentHTTPError) Error() string {
	return fmt.Sprintf("agent files %s: %s", e.op, e.message)
}

func (e *agentHTTPError) Is(target error) bool {
	return target == ErrPanelUnauthorized && e.statusCode == http.StatusUnauthorized
}

func isMissingAgentEndpoint(err error) bool {
	var httpErr *agentHTTPError
	return errors.As(err, &httpErr) && httpErr.statusCode == http.StatusNotFound
}

func (a *AgentAdapter) doJSON(ctx context.Context, method, op string, query url.Values, body any, out any) error {
	var reqBody io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		reqBody = bytes.NewReader(buf)
	}
	u := a.endpoint(op)
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.httpc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		if errBody.Error == "" {
			errBody.Error = resp.Status
		}
		return &agentHTTPError{op: op, statusCode: resp.StatusCode, message: errBody.Error}
	}
	if out != nil {
		var wrap struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&wrap); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		return json.Unmarshal(wrap.Data, out)
	}
	return nil
}

// List lists a directory.
func (a *AgentAdapter) List(ctx context.Context, path string, showHidden bool) ([]FileInfo, error) {
	result, err := a.ListPage(ctx, path, ListOptions{ShowHidden: showHidden})
	if err != nil {
		return nil, err
	}
	return result.Files, nil
}

// ListPage uses native agent pagination when available. The parser accepts
// the old array response too so file-manager can roll across mixed panel
// versions.
func (a *AgentAdapter) ListPage(ctx context.Context, path string, opts ListOptions) (*ListResult, error) {
	q := url.Values{"path": []string{path}}
	if opts.Offset > 0 {
		q.Set("offset", strconv.Itoa(opts.Offset))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if !opts.ShowHidden {
		q.Set("hide_hidden", "true")
	}
	var raw json.RawMessage
	if err := a.doJSON(ctx, http.MethodGet, "list", q, nil, &raw); err != nil {
		return nil, err
	}

	var page struct {
		Entries []agentEntry `json:"entries"`
		Total   int          `json:"total"`
	}
	if len(raw) > 0 && raw[0] == '[' {
		var entries []agentEntry
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("decode list response: %w", err)
		}
		all := make([]FileInfo, 0, len(entries))
		for _, e := range entries {
			if !opts.ShowHidden && strings.HasPrefix(e.Name, ".") {
				continue
			}
			all = append(all, e.toFileInfo(path))
		}
		return PaginateFiles(all, opts), nil
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, fmt.Errorf("decode list response: %w", err)
	}
	out := make([]FileInfo, 0, len(page.Entries))
	for _, e := range page.Entries {
		out = append(out, e.toFileInfo(path))
	}
	return &ListResult{Files: out, Total: page.Total}, nil
}

// Stat returns metadata for a single path.
func (a *AgentAdapter) Stat(ctx context.Context, path string) (*FileInfo, error) {
	q := url.Values{"path": []string{path}}
	var raw agentEntry
	if err := a.doJSON(ctx, http.MethodGet, "stat", q, nil, &raw); err != nil {
		return nil, err
	}
	parent := ""
	if i := strings.LastIndex(path, "/"); i >= 0 {
		parent = path[:i]
	}
	fi := raw.toFileInfo(parent)
	return &fi, nil
}

// Read streams a file body.
func (a *AgentAdapter) Read(ctx context.Context, path string) (io.ReadCloser, error) {
	u := a.endpoint("read") + "?" + url.Values{"path": []string{path}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.httpc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return nil, &agentHTTPError{op: "read", statusCode: resp.StatusCode, message: resp.Status + ": " + string(body)}
	}
	return resp.Body, nil
}

// Write streams a file body up.
func (a *AgentAdapter) Write(ctx context.Context, path string, r io.Reader, _ os.FileMode) error {
	u := a.endpoint("write") + "?" + url.Values{"path": []string{path}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := a.httpc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return &agentHTTPError{op: "write", statusCode: resp.StatusCode, message: resp.Status + ": " + string(body)}
	}
	return nil
}

// Mkdir creates a directory.
func (a *AgentAdapter) Mkdir(ctx context.Context, path string, mode os.FileMode) error {
	body := map[string]any{"path": path, "mode": uint32(mode)}
	return a.doJSON(ctx, http.MethodPost, "mkdir", nil, body, nil)
}

// Delete removes a file or directory.
func (a *AgentAdapter) Delete(ctx context.Context, path string) error {
	return a.doJSON(ctx, http.MethodPost, "delete", nil, map[string]string{"path": path}, nil)
}

// Move moves a path.
func (a *AgentAdapter) Move(ctx context.Context, src, dst string) error {
	return a.doJSON(ctx, http.MethodPost, "move", nil, map[string]string{"source": src, "destination": dst}, nil)
}

// Copy copies a path.
func (a *AgentAdapter) Copy(ctx context.Context, src, dst string) error {
	return a.doJSON(ctx, http.MethodPost, "copy", nil, map[string]string{"source": src, "destination": dst}, nil)
}

// Rename = Move within same parent.
func (a *AgentAdapter) Rename(ctx context.Context, oldPath, newName string) error {
	if err := validateRemoteName(newName); err != nil {
		return err
	}
	parent := ""
	if i := strings.LastIndex(oldPath, "/"); i >= 0 {
		parent = oldPath[:i+1]
	}
	return a.Move(ctx, oldPath, parent+newName)
}

// Chmod changes mode.
func (a *AgentAdapter) Chmod(ctx context.Context, path string, mode os.FileMode) error {
	body := map[string]any{"path": path, "mode": uint32(mode)}
	return a.doJSON(ctx, http.MethodPost, "chmod", nil, body, nil)
}

// Compress asks the tenant agent to create the archive in place. Older panel
// builds did not expose a native endpoint, so a 404 falls back to the legacy
// read-through/write-back implementation for rolling upgrades.
func (a *AgentAdapter) Compress(ctx context.Context, paths []string, destPath, format string) error {
	if len(paths) == 0 {
		return errors.New("paths required")
	}
	body := map[string]any{
		"paths":       paths,
		"destination": destPath,
		"format":      format,
	}
	if err := a.doJSON(ctx, http.MethodPost, "archive", nil, body, nil); err != nil {
		if !isMissingAgentEndpoint(err) {
			return err
		}
	} else {
		return nil
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		var err error
		switch format {
		case "zip":
			err = a.writeZip(ctx, pw, paths)
		case "tar.gz":
			err = a.writeTarGz(ctx, pw, paths)
		default:
			err = fmt.Errorf("unsupported format: %s", format)
		}
		_ = pw.CloseWithError(err)
		errCh <- err
	}()
	writeErr := a.Write(ctx, destPath, pr, 0o644)
	if writeErr != nil {
		_ = pr.CloseWithError(writeErr)
	}
	archiveErr := <-errCh
	if writeErr != nil {
		return writeErr
	}
	return archiveErr
}

// Extract asks the tenant agent to unpack the archive in place. A 404 falls
// back to the legacy client-side unpack path for rolling upgrades.
func (a *AgentAdapter) Extract(ctx context.Context, archivePath, destDir string) error {
	body := map[string]any{
		"archive_path": archivePath,
		"destination":  destDir,
	}
	if err := a.doJSON(ctx, http.MethodPost, "extract", nil, body, nil); err != nil {
		if !isMissingAgentEndpoint(err) {
			return err
		}
	} else {
		return nil
	}

	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return a.extractZip(ctx, archivePath, destDir)
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return a.extractTarGz(ctx, archivePath, destDir)
	default:
		return fmt.Errorf("unsupported archive format: %s", path.Base(archivePath))
	}
}

// Search asks the tenant agent to perform the recursive scan server-side.
// A 404 falls back to the legacy walk path for rolling upgrades.
func (a *AgentAdapter) Search(ctx context.Context, basePath, pattern string) ([]FileInfo, error) {
	var raw []agentEntry
	body := map[string]any{
		"path":        basePath,
		"pattern":     pattern,
		"max_results": agentSearchMaxResults,
	}
	if err := a.doJSON(ctx, http.MethodPost, "search", nil, body, &raw); err != nil {
		if !isMissingAgentEndpoint(err) {
			return nil, err
		}
	} else {
		out := make([]FileInfo, 0, len(raw))
		for _, entry := range raw {
			out = append(out, entry.toFileInfo("."))
		}
		return out, nil
	}

	lowerPattern := strings.ToLower(pattern)
	var results []FileInfo
	err := a.walk(ctx, cleanRemotePath(basePath), func(info FileInfo) error {
		if strings.Contains(strings.ToLower(info.Name), lowerPattern) {
			results = append(results, info)
		}
		return nil
	})
	return results, err
}

func (a *AgentAdapter) writeZip(ctx context.Context, w io.Writer, paths []string) error {
	zw := zip.NewWriter(w)
	for _, src := range paths {
		root := cleanRemotePath(src)
		baseDir := remoteDir(root)
		if err := a.walk(ctx, root, func(info FileInfo) error {
			name, err := remoteRel(baseDir, info.Path)
			if err != nil {
				return err
			}
			header := &zip.FileHeader{
				Name:     name,
				Modified: info.ModTime,
			}
			header.SetMode(info.Mode)
			if info.IsDir {
				header.Name = strings.TrimRight(header.Name, "/") + "/"
			} else {
				header.Method = zip.Deflate
			}
			fw, err := zw.CreateHeader(header)
			if err != nil {
				return err
			}
			if info.IsDir {
				return nil
			}
			rc, err := a.Read(ctx, info.Path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(fw, rc)
			closeErr := rc.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		}); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func (a *AgentAdapter) writeTarGz(ctx context.Context, w io.Writer, paths []string) error {
	gw := gzip.NewWriter(w)
	tw := tar.NewWriter(gw)
	for _, src := range paths {
		root := cleanRemotePath(src)
		baseDir := remoteDir(root)
		if err := a.walk(ctx, root, func(info FileInfo) error {
			name, err := remoteRel(baseDir, info.Path)
			if err != nil {
				return err
			}
			mode := int64(info.Mode.Perm())
			if mode == 0 {
				mode = 0o644
				if info.IsDir {
					mode = 0o755
				}
			}
			header := &tar.Header{
				Name:    name,
				Mode:    mode,
				ModTime: info.ModTime,
				Size:    info.Size,
			}
			if info.IsDir {
				header.Typeflag = tar.TypeDir
				header.Size = 0
			} else {
				header.Typeflag = tar.TypeReg
			}
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			if info.IsDir {
				return nil
			}
			rc, err := a.Read(ctx, info.Path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, rc)
			closeErr := rc.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		}); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return err
	}
	return gw.Close()
}

func (a *AgentAdapter) extractZip(ctx context.Context, archivePath, destDir string) error {
	rc, err := a.Read(ctx, archivePath)
	if err != nil {
		return err
	}
	data, readErr := readCapped(rc, maxArchiveCompressedBytes)
	closeErr := rc.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	var budget archiveBudget
	for _, f := range zr.File {
		size, err := declaredSize(f.UncompressedSize64)
		if err != nil {
			return err
		}
		if err := budget.reserve(size); err != nil {
			return fmt.Errorf("archive entry %s: %w", f.Name, err)
		}
		if f.FileInfo().Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsupported archive entry type: %s", f.Name)
		}
		target, err := archiveTarget(destDir, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			mode := archiveFileMode(f.Mode(), 0o755)
			if err := a.Mkdir(ctx, target, mode); err != nil {
				return err
			}
			continue
		}
		mode := archiveFileMode(f.Mode(), 0o644)
		if err := a.Mkdir(ctx, remoteDir(target), 0o755); err != nil {
			return err
		}
		fr, err := f.Open()
		if err != nil {
			return err
		}
		writeErr := a.Write(ctx, target, fr, mode)
		closeErr := fr.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err := a.Chmod(ctx, target, mode); err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentAdapter) extractTarGz(ctx context.Context, archivePath, destDir string) error {
	rc, err := a.Read(ctx, archivePath)
	if err != nil {
		return err
	}
	defer rc.Close() //nolint:errcheck
	gr, err := gzip.NewReader(rc)
	if err != nil {
		return err
	}
	defer gr.Close() //nolint:errcheck
	tr := tar.NewReader(gr)
	var budget archiveBudget
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := budget.reserve(header.Size); err != nil {
			return fmt.Errorf("archive entry %s: %w", header.Name, err)
		}
		target, err := archiveTarget(destDir, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			mode := archiveModeFromHeader(header.Mode, 0o755)
			if err := a.Mkdir(ctx, target, mode); err != nil {
				return err
			}
		case tar.TypeReg:
			mode := archiveModeFromHeader(header.Mode, 0o644)
			if err := a.Mkdir(ctx, remoteDir(target), 0o755); err != nil {
				return err
			}
			if err := a.Write(ctx, target, tr, mode); err != nil {
				return err
			}
			if err := a.Chmod(ctx, target, mode); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry type: %s", header.Name)
		}
	}
}

func (a *AgentAdapter) walk(ctx context.Context, root string, fn func(FileInfo) error) error {
	info, err := a.Stat(ctx, root)
	if err != nil {
		return err
	}
	if info.Path == "" || info.Path == "." {
		info.Path = cleanRemotePath(root)
	}
	if err := fn(*info); err != nil {
		return err
	}
	if !info.IsDir {
		return nil
	}
	children, err := a.List(ctx, info.Path, true)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := a.walk(ctx, child.Path, fn); err != nil {
			return err
		}
	}
	return nil
}

func archiveTarget(destDir, name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || path.IsAbs(name) {
		return "", fmt.Errorf("invalid file path in archive: %s", name)
	}
	cleanName := path.Clean(name)
	if cleanName == "." || cleanName == ".." || strings.HasPrefix(cleanName, "../") {
		return "", fmt.Errorf("invalid file path in archive: %s", name)
	}
	dest := cleanRemotePath(destDir)
	target := remoteJoin(dest, cleanName)
	if dest != "." && target != dest && !strings.HasPrefix(target, strings.TrimRight(dest, "/")+"/") {
		return "", fmt.Errorf("invalid file path in archive: %s", name)
	}
	return target, nil
}

func cleanRemotePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "."
	}
	cleaned := path.Clean(p)
	if cleaned == "/" || cleaned == "" {
		return "."
	}
	return strings.TrimPrefix(cleaned, "/")
}

func remoteDir(p string) string {
	cleaned := cleanRemotePath(p)
	if cleaned == "." {
		return "."
	}
	dir := path.Dir(cleaned)
	if dir == "" || dir == "/" {
		return "."
	}
	return dir
}

func remoteJoin(elem ...string) string {
	joined := path.Join(elem...)
	if joined == "" || joined == "/" {
		return "."
	}
	return strings.TrimPrefix(joined, "/")
}

func remoteRel(base, target string) (string, error) {
	base = cleanRemotePath(base)
	target = cleanRemotePath(target)
	if base == "." {
		return target, nil
	}
	if target == base {
		return path.Base(target), nil
	}
	prefix := strings.TrimRight(base, "/") + "/"
	if strings.HasPrefix(target, prefix) {
		return strings.TrimPrefix(target, prefix), nil
	}
	return "", fmt.Errorf("path %q is outside archive base %q", target, base)
}

// agentEntry mirrors the JSON shape entryToMap emits on the panel
// side (see core/internal/api/account/files_proxy.go::entryToMap).
type agentEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Mode     uint32 `json:"mode"`
	IsDir    bool   `json:"is_dir"`
	MimeType string `json:"mime_type"`
	ModTime  string `json:"mod_time"`
}

func (e agentEntry) toFileInfo(parent string) FileInfo {
	t, _ := time.Parse(time.RFC3339Nano, e.ModTime)
	full := e.Name
	if e.Path != "" {
		full = cleanRemotePath(e.Path)
	}
	parent = cleanRemotePath(parent)
	if parent != "." {
		full = remoteJoin(parent, e.Name)
	}
	return FileInfo{
		Name:     e.Name,
		Path:     full,
		Size:     e.Size,
		Mode:     os.FileMode(e.Mode),
		IsDir:    e.IsDir,
		MimeType: e.MimeType,
		ModTime:  t,
	}
}

// DirectoryUsage returns a one-level, largest-first disk-usage
// breakdown of path via the agent's FileService.DirectoryUsage,
// proxied through the panel core.
func (a *AgentAdapter) DirectoryUsage(ctx context.Context, path string) ([]DirUsageEntry, error) {
	q := url.Values{"path": []string{path}}
	var resp struct {
		Entries []DirUsageEntry `json:"entries"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "directory-usage", q, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Entries == nil {
		resp.Entries = []DirUsageEntry{}
	}
	return resp.Entries, nil
}
