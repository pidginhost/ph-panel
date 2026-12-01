package adapter

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentCompressFallbackPreservesUnauthorized(t *testing.T) {
	for _, format := range []string{"zip", "tar.gz"} {
		t.Run(format, func(t *testing.T) {
			panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/account/agent-files/archive":
					w.WriteHeader(http.StatusNotFound)
				case "/api/account/agent-files/stat":
					w.WriteHeader(http.StatusUnauthorized)
				case "/api/account/agent-files/write":
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						w.WriteHeader(http.StatusBadRequest)
					}
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			t.Cleanup(panel.Close)
			a, err := NewAgentAdapter(panel.URL, "token")
			require.NoError(t, err)
			err = a.Compress(t.Context(), []string{"docs/a.txt"}, "docs/archive."+format, format)
			require.ErrorIs(t, err, ErrPanelUnauthorized)
		})
	}
}

// agentAdapterAnswering returns an adapter whose panel answers every request
// with status and a JSON error body.
func agentAdapterAnswering(t *testing.T, status int) *AgentAdapter {
	t.Helper()
	a, err := NewAgentAdapter("http://agent-files.test", "token")
	require.NoError(t, err)
	a.httpc = agentFileTestClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"upstream detail"}`)
	}))
	return a
}

// The access token core embeds in the launch token expires long before the
// app session does. Every operation must report that rejection as
// ErrPanelUnauthorized so the API layer can send the SPA back to the panel.
func TestAgentAdapterReportsPanelUnauthorized(t *testing.T) {
	a := agentAdapterAnswering(t, http.StatusUnauthorized)
	ctx := t.Context()

	ops := map[string]func() error{
		"list": func() error { _, err := a.List(ctx, "docs", false); return err },
		"stat": func() error { _, err := a.Stat(ctx, "docs/a.txt"); return err },
		"read": func() error {
			rc, err := a.Read(ctx, "docs/a.txt")
			if rc != nil {
				_ = rc.Close()
			}
			return err
		},
		"write":           func() error { return a.Write(ctx, "docs/a.txt", strings.NewReader("x"), 0o644) },
		"mkdir":           func() error { return a.Mkdir(ctx, "docs/new", 0o755) },
		"delete":          func() error { return a.Delete(ctx, "docs/a.txt") },
		"move":            func() error { return a.Move(ctx, "docs/a.txt", "docs/b.txt") },
		"chmod":           func() error { return a.Chmod(ctx, "docs/a.txt", 0o600) },
		"compress":        func() error { return a.Compress(ctx, []string{"docs/a.txt"}, "docs/a.zip", "zip") },
		"extract":         func() error { return a.Extract(ctx, "docs/a.zip", "docs") },
		"search":          func() error { _, err := a.Search(ctx, "docs", "a"); return err },
		"directory usage": func() error { _, err := a.DirectoryUsage(ctx, "docs"); return err },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			err := op()
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrPanelUnauthorized)
		})
	}
}

func TestAgentAdapterKeepsOtherUpstreamFailuresDistinct(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		a := agentAdapterAnswering(t, status)

		_, listErr := a.List(t.Context(), "docs", false)
		require.Error(t, listErr)
		assert.False(t, errors.Is(listErr, ErrPanelUnauthorized), "status %d", status)

		writeErr := a.Write(t.Context(), "docs/a.txt", strings.NewReader("x"), 0o644)
		require.Error(t, writeErr)
		assert.False(t, errors.Is(writeErr, ErrPanelUnauthorized), "status %d", status)
	}
}
