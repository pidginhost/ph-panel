package adapter

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// CPanelAdapter implements StorageAdapter via the cPanel UAPI (HTTPS on port 2083).
// This avoids FTP passive port firewall issues entirely.
type CPanelAdapter struct {
	client   *http.Client
	baseURL  string // https://hostname:2083
	username string
	token    string // API token
	rootPath string
}

// CPanelConfig holds connection parameters for a cPanel server.
type CPanelConfig struct {
	Host     string // hostname (without port)
	Port     int    // default 2083
	Username string
	Token    string // cPanel API token (create in cPanel → Security → Manage API Tokens)
	RootPath string // e.g. "/home/user" or "/"
	// InsecureSkipTLSVerify accepts any server certificate. cPanel hosts
	// often present a self-signed one, but that is a per-connection decision
	// the user makes; the default verifies.
	InsecureSkipTLSVerify bool
}

// cpanelTLSConfig builds the UAPI client TLS configuration for cfg.
func cpanelTLSConfig(cfg CPanelConfig) *tls.Config {
	return &tls.Config{
		ServerName: cfg.Host,
		MinVersion: tls.VersionTLS12,
		// #nosec G402 -- off by default; only set when the user opts a single connection out of verification
		InsecureSkipVerify: cfg.InsecureSkipTLSVerify,
	}
}

// NewCPanelAdapter creates a cPanel adapter using the UAPI over HTTPS.
func NewCPanelAdapter(cfg CPanelConfig) (*CPanelAdapter, error) {
	if cfg.Port == 0 {
		cfg.Port = 2083
	}
	if cfg.Username == "" || cfg.Token == "" {
		return nil, errors.New("cpanel adapter requires username and API token")
	}

	root := cfg.RootPath
	if root == "" {
		root = fmt.Sprintf("/home/%s", cfg.Username)
	}
	root = path.Clean(root)

	baseURL := fmt.Sprintf("https://%s:%d", cfg.Host, cfg.Port)

	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: cpanelTLSConfig(cfg),
		},
	}

	a := &CPanelAdapter{
		client:   client,
		baseURL:  baseURL,
		username: cfg.Username,
		token:    cfg.Token,
		rootPath: root,
	}

	// Test connection
	_, err := a.uapiGet("Fileman", "list_files", url.Values{
		"dir":                 {root},
		"include_mime":        {"1"},
		"include_hash":        {"0"},
		"include_permissions": {"1"},
	})
	if err != nil {
		return nil, fmt.Errorf("cpanel connect test: %w", err)
	}

	return a, nil
}

func (a *CPanelAdapter) Close() error {
	return nil
}

// --- UAPI helpers ---

type uapiResponse struct {
	Status   int             `json:"status"`
	Data     json.RawMessage `json:"data"`
	Errors   []string        `json:"errors"`
	Messages []string        `json:"messages"`
}

func (a *CPanelAdapter) uapiGet(module, function string, params url.Values) (*uapiResponse, error) {
	u := fmt.Sprintf("%s/execute/%s/%s?%s", a.baseURL, module, function, params.Encode())
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("cpanel %s:%s", a.username, a.token))

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("cpanel HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result uapiResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("cpanel parse response: %w", err)
	}
	if result.Status != 1 {
		errMsg := "unknown error"
		if len(result.Errors) > 0 {
			errMsg = strings.Join(result.Errors, "; ")
		}
		return nil, fmt.Errorf("cpanel: %s", errMsg)
	}
	return &result, nil
}

func (a *CPanelAdapter) uapiPost(module, function string, params url.Values) (*uapiResponse, error) {
	u := fmt.Sprintf("%s/execute/%s/%s", a.baseURL, module, function)
	req, err := http.NewRequest("POST", u, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("cpanel %s:%s", a.username, a.token))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("cpanel HTTP %d: %s", resp.StatusCode, string(body))
	}

	var result uapiResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("cpanel parse response: %w", err)
	}
	if result.Status != 1 {
		errMsg := "unknown error"
		if len(result.Errors) > 0 {
			errMsg = strings.Join(result.Errors, "; ")
		}
		return nil, fmt.Errorf("cpanel: %s", errMsg)
	}
	return &result, nil
}

// --- Path helpers ---

func (a *CPanelAdapter) resolve(p string) (string, error) {
	cleaned := path.Clean(p)
	var abs string
	if path.IsAbs(cleaned) {
		abs = cleaned
	} else {
		abs = path.Join(a.rootPath, cleaned)
	}
	abs = path.Clean(abs)
	if a.rootPath == "/" {
		return abs, nil
	}
	if abs != a.rootPath && !strings.HasPrefix(abs, a.rootPath+"/") {
		return "", fmt.Errorf("path outside root: %s", p)
	}
	return abs, nil
}

func (a *CPanelAdapter) relPath(abs string) string {
	rel := strings.TrimPrefix(abs, a.rootPath)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return "."
	}
	return rel
}

// --- StorageAdapter implementation ---

type cpanelFileEntry struct {
	File      string `json:"file"`
	FullPath  string `json:"fullpath"`
	Type      string `json:"type"` // "file" or "dir"
	Size      int64  `json:"size"`
	Mtime     int64  `json:"mtime"`
	Niceperms string `json:"niceperms"` // e.g. "0755"
	MimeType  string `json:"mimetype"`
	IsDir     bool
}

func (a *CPanelAdapter) List(_ context.Context, dirPath string, showHidden bool) ([]FileInfo, error) {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return nil, err
	}

	params := url.Values{
		"dir":                 {abs},
		"include_mime":        {"1"},
		"include_hash":        {"0"},
		"include_permissions": {"1"},
	}
	if showHidden {
		params.Set("show_hidden", "1")
	}

	resp, err := a.uapiGet("Fileman", "list_files", params)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", abs, err)
	}

	var entries []cpanelFileEntry
	if err := json.Unmarshal(resp.Data, &entries); err != nil {
		return nil, fmt.Errorf("parse list: %w", err)
	}

	var files []FileInfo
	for _, e := range entries {
		if e.File == "." || e.File == ".." {
			continue
		}
		if !showHidden && strings.HasPrefix(e.File, ".") {
			continue
		}
		isDir := e.Type == "dir"
		fullPath := path.Join(abs, e.File)
		mode := parsePermString(e.Niceperms, isDir)

		mimeType := e.MimeType
		if mimeType == "" {
			mimeType = detectMIME(e.File, isDir)
		}

		files = append(files, FileInfo{
			Name:     e.File,
			Path:     a.relPath(fullPath),
			Size:     e.Size,
			Mode:     mode,
			ModTime:  time.Unix(e.Mtime, 0),
			IsDir:    isDir,
			MimeType: mimeType,
		})
	}
	return files, nil
}

func (a *CPanelAdapter) ListPage(_ context.Context, dirPath string, opts ListOptions) (*ListResult, error) {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return nil, err
	}

	params := url.Values{
		"dir":                 {abs},
		"include_mime":        {"1"},
		"include_permissions": {"1"},
	}
	if opts.ShowHidden {
		params.Set("show_hidden", "1")
	}
	// cPanel UAPI supports paginate via api.chunk.enable, api.chunk.start, api.chunk.size
	if opts.Limit > 0 {
		params.Set("api.chunk.enable", "1")
		params.Set("api.chunk.start", fmt.Sprintf("%d", opts.Offset+1)) // 1-indexed
		params.Set("api.chunk.size", fmt.Sprintf("%d", opts.Limit))
	}

	resp, err := a.uapiGet("Fileman", "list_files", params)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", abs, err)
	}

	var entries []cpanelFileEntry
	if err := json.Unmarshal(resp.Data, &entries); err != nil {
		return nil, fmt.Errorf("parse list: %w", err)
	}

	var files []FileInfo
	for _, e := range entries {
		if e.File == "." || e.File == ".." {
			continue
		}
		if !opts.ShowHidden && strings.HasPrefix(e.File, ".") {
			continue
		}
		isDir := e.Type == "dir"
		fullPath := path.Join(abs, e.File)
		mode := parsePermString(e.Niceperms, isDir)
		mimeType := e.MimeType
		if mimeType == "" {
			mimeType = detectMIME(e.File, isDir)
		}
		files = append(files, FileInfo{
			Name:     e.File,
			Path:     a.relPath(fullPath),
			Size:     e.Size,
			Mode:     mode,
			ModTime:  time.Unix(e.Mtime, 0),
			IsDir:    isDir,
			MimeType: mimeType,
		})
	}

	// Total count: if pagination was used, get it from metadata; otherwise len
	total := len(files)
	if opts.Limit > 0 {
		// cPanel returns total in metadata.chunk.records, but we'd need to parse it
		// For now, if we got a full page, assume there's more
		if len(files) == opts.Limit {
			total = opts.Offset + opts.Limit + 1 // signal "more available"
		} else {
			total = opts.Offset + len(files)
		}
	}

	return &ListResult{Files: files, Total: total}, nil
}

func (a *CPanelAdapter) Stat(_ context.Context, filePath string) (*FileInfo, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}

	// List parent directory and find the entry
	dir := path.Dir(abs)
	name := path.Base(abs)

	params := url.Values{
		"dir":                 {dir},
		"include_mime":        {"1"},
		"include_permissions": {"1"},
	}

	resp, err := a.uapiGet("Fileman", "list_files", params)
	if err != nil {
		return nil, err
	}

	var entries []cpanelFileEntry
	json.Unmarshal(resp.Data, &entries) //nolint:errcheck

	for _, e := range entries {
		if e.File == name {
			isDir := e.Type == "dir"
			mode := parsePermString(e.Niceperms, isDir)
			return &FileInfo{
				Name:     e.File,
				Path:     a.relPath(abs),
				Size:     e.Size,
				Mode:     mode,
				ModTime:  time.Unix(e.Mtime, 0),
				IsDir:    isDir,
				MimeType: e.MimeType,
			}, nil
		}
	}
	return nil, fmt.Errorf("not found: %s", filePath)
}

func (a *CPanelAdapter) Read(_ context.Context, filePath string) (io.ReadCloser, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}

	resp, err := a.uapiGet("Fileman", "get_file_content", url.Values{
		"dir":  {path.Dir(abs)},
		"file": {path.Base(abs)},
	})
	if err != nil {
		return nil, err
	}

	var content struct {
		Content string `json:"content"`
	}
	json.Unmarshal(resp.Data, &content) //nolint:errcheck
	return io.NopCloser(strings.NewReader(content.Content)), nil
}

func (a *CPanelAdapter) Write(_ context.Context, filePath string, r io.Reader, _ os.FileMode) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}

	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "save_file_content", url.Values{
		"dir":     {path.Dir(abs)},
		"file":    {path.Base(abs)},
		"content": {string(data)},
	})
	return err
}

func (a *CPanelAdapter) Mkdir(_ context.Context, dirPath string, _ os.FileMode) error {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "mkdir", url.Values{
		"path":     {path.Dir(abs)},
		"new_name": {path.Base(abs)},
	})
	return err
}

func (a *CPanelAdapter) Delete(_ context.Context, filePath string) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	if abs == a.rootPath {
		return errors.New("cannot delete root directory")
	}

	_, err = a.uapiPost("Fileman", "trash", url.Values{
		"dir":   {path.Dir(abs)},
		"files": {path.Base(abs)},
	})
	return err
}

func (a *CPanelAdapter) Move(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":          {"move"},
		"sourcefiles": {absSrc},
		"destfiles":   {path.Dir(absDst)},
	})
	return err
}

func (a *CPanelAdapter) Copy(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":          {"copy"},
		"sourcefiles": {absSrc},
		"destfiles":   {path.Dir(absDst)},
	})
	return err
}

func (a *CPanelAdapter) Rename(_ context.Context, filePath, newName string) error {
	if err := validateRemoteName(newName); err != nil {
		return err
	}
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	newAbs, err := a.resolve(path.Join(path.Dir(abs), newName))
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":          {"rename"},
		"sourcefiles": {abs},
		"destfiles":   {newAbs},
	})
	return err
}

func (a *CPanelAdapter) Chmod(_ context.Context, filePath string, mode os.FileMode) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":          {"chmod"},
		"sourcefiles": {abs},
		"perms":       {fmt.Sprintf("%o", mode.Perm())},
	})
	return err
}

func (a *CPanelAdapter) Compress(_ context.Context, paths []string, destPath, format string) error {
	absDest, err := a.resolve(destPath)
	if err != nil {
		return err
	}

	var absPaths []string
	for _, p := range paths {
		abs, err := a.resolve(p)
		if err != nil {
			return err
		}
		absPaths = append(absPaths, abs)
	}

	var compressType string
	switch format {
	case "tar.gz":
		compressType = "targz"
	case "zip":
		compressType = "zip"
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":            {"compress"},
		"sourcefiles":   absPaths,
		"destfiles":     {absDest},
		"compress_type": {compressType},
	})
	return err
}

func (a *CPanelAdapter) Extract(_ context.Context, archivePath, destDir string) error {
	absArchive, err := a.resolve(archivePath)
	if err != nil {
		return err
	}
	absDest, err := a.resolve(destDir)
	if err != nil {
		return err
	}

	_, err = a.uapiPost("Fileman", "fileop", url.Values{
		"op":          {"extract"},
		"sourcefiles": {absArchive},
		"destfiles":   {absDest},
	})
	return err
}

func (a *CPanelAdapter) Search(_ context.Context, basePath, pattern string) ([]FileInfo, error) {
	abs, err := a.resolve(basePath)
	if err != nil {
		return nil, err
	}

	// cPanel doesn't have a native search — do recursive listing with filter
	var results []FileInfo
	a.searchRecursive(abs, strings.ToLower(pattern), &results)
	return results, nil
}

func (a *CPanelAdapter) searchRecursive(dir, pattern string, results *[]FileInfo) {
	resp, err := a.uapiGet("Fileman", "list_files", url.Values{
		"dir":          {dir},
		"show_hidden":  {"1"},
		"include_mime": {"1"},
	})
	if err != nil {
		return
	}

	var entries []cpanelFileEntry
	json.Unmarshal(resp.Data, &entries) //nolint:errcheck

	for _, e := range entries {
		if e.File == "." || e.File == ".." {
			continue
		}
		fullPath := path.Join(dir, e.File)
		isDir := e.Type == "dir"

		if strings.Contains(strings.ToLower(e.File), pattern) {
			*results = append(*results, FileInfo{
				Name:     e.File,
				Path:     a.relPath(fullPath),
				Size:     e.Size,
				Mode:     parsePermString(e.Niceperms, isDir),
				ModTime:  time.Unix(e.Mtime, 0),
				IsDir:    isDir,
				MimeType: e.MimeType,
			})
		}
		if isDir {
			a.searchRecursive(fullPath, pattern, results)
		}
	}
}

// parsePermString converts "0755" to os.FileMode
func parsePermString(perms string, isDir bool) os.FileMode {
	var mode os.FileMode
	for _, c := range perms {
		if c >= '0' && c <= '7' {
			mode = mode*8 + os.FileMode(c-'0')
		}
	}
	if isDir {
		mode |= os.ModeDir
	}
	return mode
}
