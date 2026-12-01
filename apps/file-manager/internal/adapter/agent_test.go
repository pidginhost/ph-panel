package adapter

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAgentAdapterSearchUsesNativeEndpoint(t *testing.T) {
	fake := newAgentFileServer(t)
	fake.addDir("docs")
	fake.addFile("docs/README.md", "hello")
	fake.addDir("docs/src")
	fake.addFile("docs/src/main.go", "package main")
	fake.addFile("docs/src/readme-notes.txt", "notes")
	defer fake.Close()

	a := fake.adapter(t)

	results, err := a.Search(t.Context(), "docs", "readme")
	require.NoError(t, err)

	got := filePaths(results)
	require.Equal(t, []string{"docs/README.md", "docs/src/readme-notes.txt"}, got)
	require.Equal(t, []agentSearchRequest{{
		Path:       "docs",
		Pattern:    "readme",
		MaxResults: 1000,
	}}, fake.searchRequests)
}

func TestAgentAdapterListPageUsesNativePagination(t *testing.T) {
	fake := newAgentFileServer(t)
	fake.addDir("docs")
	fake.addFile("docs/.secret", "hidden")
	fake.addFile("docs/a.txt", "a")
	fake.addFile("docs/b.txt", "b")
	fake.addFile("docs/c.txt", "c")
	defer fake.Close()

	a := fake.adapter(t)

	result, err := a.ListPage(t.Context(), "docs", ListOptions{Offset: 1, Limit: 1})
	require.NoError(t, err)

	require.Equal(t, 3, result.Total)
	require.Equal(t, []string{"docs/b.txt"}, filePaths(result.Files))
	require.Equal(t, []agentListRequest{{
		Path:       "docs",
		Offset:     1,
		Limit:      1,
		HideHidden: true,
	}}, fake.listRequests)
}

func TestAgentAdapterCompressUsesNativeArchiveEndpoint(t *testing.T) {
	fake := newAgentFileServer(t)
	fake.addDir("docs")
	fake.addFile("docs/README.md", "hello")
	fake.addDir("docs/src")
	fake.addFile("docs/src/main.go", "package main")
	defer fake.Close()

	a := fake.adapter(t)

	err := a.Compress(t.Context(), []string{"docs"}, "docs.zip", "zip")
	require.NoError(t, err)

	require.Equal(t, []agentArchiveRequest{{
		Paths:       []string{"docs"},
		Destination: "docs.zip",
		Format:      "zip",
	}}, fake.archiveRequests)
	require.Empty(t, fake.writes)
}

func TestAgentAdapterExtractUsesNativeExtractEndpoint(t *testing.T) {
	fake := newAgentFileServer(t)
	defer fake.Close()

	a := fake.adapter(t)

	err := a.Extract(t.Context(), "backup.zip", "restore")
	require.NoError(t, err)

	require.Equal(t, []agentExtractRequest{{
		ArchivePath: "backup.zip",
		Destination: "restore",
	}}, fake.extractRequests)
	require.Empty(t, fake.writes)
}

func TestAgentAdapterDirectoryUsageUsesNativeEndpoint(t *testing.T) {
	fake := newAgentFileServer(t)
	fake.directoryUsageEntries = []DirUsageEntry{
		{Name: "assets", Path: "public_html/assets", IsDir: true, Size: 500},
		{Name: "index.php", Path: "public_html/index.php", Size: 100},
	}
	defer fake.Close()

	a := fake.adapter(t)
	entries, err := a.DirectoryUsage(t.Context(), "public_html")
	require.NoError(t, err)
	require.Equal(t, fake.directoryUsageEntries, entries)
	require.Equal(t, []string{"public_html"}, fake.directoryUsageRequests)
}

func filePaths(files []FileInfo) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Path)
	}
	sort.Strings(out)
	return out
}

type agentFileServer struct {
	t                      *testing.T
	URL                    string
	httpc                  *http.Client
	entries                map[string]agentEntry
	files                  map[string][]byte
	writes                 map[string][]byte
	mkdirs                 map[string]bool
	listRequests           []agentListRequest
	searchRequests         []agentSearchRequest
	archiveRequests        []agentArchiveRequest
	extractRequests        []agentExtractRequest
	directoryUsageRequests []string
	directoryUsageEntries  []DirUsageEntry
}

type agentListRequest struct {
	Path       string
	Offset     int
	Limit      int
	HideHidden bool
}

type agentSearchRequest struct {
	Path       string `json:"path"`
	Pattern    string `json:"pattern"`
	MaxResults int    `json:"max_results"`
}

type agentArchiveRequest struct {
	Paths       []string `json:"paths"`
	Destination string   `json:"destination"`
	Format      string   `json:"format"`
}

type agentExtractRequest struct {
	ArchivePath string `json:"archive_path"`
	Destination string `json:"destination"`
}

func newAgentFileServer(t *testing.T) *agentFileServer {
	t.Helper()
	f := &agentFileServer{
		t:       t,
		entries: map[string]agentEntry{},
		files:   map[string][]byte{},
		writes:  map[string][]byte{},
		mkdirs:  map[string]bool{},
	}
	f.addDir(".")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/account/agent-files/list", f.handleList)
	mux.HandleFunc("/api/account/agent-files/stat", f.handleStat)
	mux.HandleFunc("/api/account/agent-files/read", f.handleRead)
	mux.HandleFunc("/api/account/agent-files/write", f.handleWrite)
	mux.HandleFunc("/api/account/agent-files/mkdir", f.handleMkdir)
	mux.HandleFunc("/api/account/agent-files/chmod", f.handleOK)
	mux.HandleFunc("/api/account/agent-files/search", f.handleSearch)
	mux.HandleFunc("/api/account/agent-files/archive", f.handleArchive)
	mux.HandleFunc("/api/account/agent-files/extract", f.handleExtract)
	mux.HandleFunc("/api/account/agent-files/directory-usage", f.handleDirectoryUsage)
	f.URL = "http://agent-files.test"
	f.httpc = agentFileTestClient(mux)
	return f
}

func (f *agentFileServer) Close() {}

func (f *agentFileServer) adapter(t *testing.T) *AgentAdapter {
	t.Helper()
	a, err := NewAgentAdapter(f.URL, "token")
	require.NoError(t, err)
	a.httpc = f.httpc
	return a
}

type agentFileRoundTripFunc func(*http.Request) (*http.Response, error)

func (f agentFileRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func agentFileTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: agentFileRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}

func (f *agentFileServer) addDir(path string) {
	clean := cleanAgentTestPath(path)
	f.entries[clean] = agentEntry{
		Name:    baseAgentTestPath(clean),
		Path:    clean,
		IsDir:   true,
		Mode:    uint32(0o755),
		ModTime: time.Unix(1700000000, 0).Format(time.RFC3339Nano),
	}
}

func (f *agentFileServer) addFile(path string, body any) {
	clean := cleanAgentTestPath(path)
	var data []byte
	switch v := body.(type) {
	case string:
		data = []byte(v)
	case []byte:
		data = append([]byte(nil), v...)
	default:
		f.t.Fatalf("unsupported file body type %T", body)
	}
	f.entries[clean] = agentEntry{
		Name:    baseAgentTestPath(clean),
		Path:    clean,
		Size:    int64(len(data)),
		Mode:    uint32(0o644),
		ModTime: time.Unix(1700000000, 0).Format(time.RFC3339Nano),
	}
	f.files[clean] = data
}

func (f *agentFileServer) handleList(w http.ResponseWriter, r *http.Request) {
	parent := cleanAgentTestPath(r.URL.Query().Get("path"))
	req := agentListRequest{
		Path:       parent,
		Offset:     queryInt(r, "offset"),
		Limit:      queryInt(r, "limit"),
		HideHidden: r.URL.Query().Get("hide_hidden") == "true",
	}
	f.listRequests = append(f.listRequests, req)
	var entries []agentEntry
	prefix := ""
	if parent != "." {
		prefix = parent + "/"
	}
	for path, entry := range f.entries {
		if path == parent || !strings.HasPrefix(path, prefix) {
			continue
		}
		rest := strings.TrimPrefix(path, prefix)
		if strings.Contains(rest, "/") {
			continue
		}
		if req.HideHidden && strings.HasPrefix(entry.Name, ".") {
			continue
		}
		entry.Path = entry.Name
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	total := len(entries)
	if req.Offset > 0 {
		if req.Offset >= len(entries) {
			entries = []agentEntry{}
		} else {
			entries = entries[req.Offset:]
		}
	}
	if req.Limit > 0 && len(entries) > req.Limit {
		entries = entries[:req.Limit]
	}
	writeAgentData(w, map[string]any{"entries": entries, "total": total})
}

func (f *agentFileServer) handleStat(w http.ResponseWriter, r *http.Request) {
	path := cleanAgentTestPath(r.URL.Query().Get("path"))
	entry, ok := f.entries[path]
	if !ok {
		http.Error(w, "missing", http.StatusNotFound)
		return
	}
	entry.Path = entry.Name
	writeAgentData(w, entry)
}

func (f *agentFileServer) handleRead(w http.ResponseWriter, r *http.Request) {
	path := cleanAgentTestPath(r.URL.Query().Get("path"))
	data, ok := f.files[path]
	if !ok {
		http.Error(w, "missing", http.StatusNotFound)
		return
	}
	_, _ = w.Write(data)
}

func (f *agentFileServer) handleWrite(w http.ResponseWriter, r *http.Request) {
	path := cleanAgentTestPath(r.URL.Query().Get("path"))
	body, err := io.ReadAll(r.Body)
	require.NoError(f.t, err)
	f.writes[path] = body
	f.addFile(path, body)
	writeAgentData(w, map[string]bool{"success": true})
}

func (f *agentFileServer) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
	path := cleanAgentTestPath(req.Path)
	f.mkdirs[path] = true
	f.addDir(path)
	writeAgentData(w, map[string]bool{"success": true})
}

func (f *agentFileServer) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req agentSearchRequest
	require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
	f.searchRequests = append(f.searchRequests, req)

	base := cleanAgentTestPath(req.Path)
	prefix := ""
	if base != "." {
		prefix = base + "/"
	}
	var entries []agentEntry
	for p, entry := range f.entries {
		if p == "." || (base != "." && p != base && !strings.HasPrefix(p, prefix)) {
			continue
		}
		if strings.Contains(strings.ToLower(entry.Name), strings.ToLower(req.Pattern)) {
			entry.Path = p
			entries = append(entries, entry)
			if req.MaxResults > 0 && len(entries) >= req.MaxResults {
				break
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	writeAgentData(w, entries)
}

func (f *agentFileServer) handleArchive(w http.ResponseWriter, r *http.Request) {
	var req agentArchiveRequest
	require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
	f.archiveRequests = append(f.archiveRequests, req)
	writeAgentData(w, map[string]bool{"success": true})
}

func (f *agentFileServer) handleExtract(w http.ResponseWriter, r *http.Request) {
	var req agentExtractRequest
	require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
	f.extractRequests = append(f.extractRequests, req)
	writeAgentData(w, map[string]bool{"success": true})
}

func (f *agentFileServer) handleDirectoryUsage(w http.ResponseWriter, r *http.Request) {
	f.directoryUsageRequests = append(f.directoryUsageRequests, r.URL.Query().Get("path"))
	writeAgentData(w, map[string]any{"entries": f.directoryUsageEntries})
}

func (f *agentFileServer) handleOK(w http.ResponseWriter, _ *http.Request) {
	writeAgentData(w, map[string]bool{"success": true})
}

func writeAgentData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func cleanAgentTestPath(p string) string {
	p, _ = url.PathUnescape(p)
	p = strings.TrimPrefix(p, "/")
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		return "."
	}
	return p
}

func baseAgentTestPath(p string) string {
	if p == "." {
		return "."
	}
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func queryInt(r *http.Request, name string) int {
	value := r.URL.Query().Get(name)
	if value == "" {
		return 0
	}
	var out int
	_, _ = fmt.Sscanf(value, "%d", &out)
	return out
}
