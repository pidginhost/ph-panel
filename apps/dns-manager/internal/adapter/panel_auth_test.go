package adapter

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPanelAdapterPreservesUnauthorizedWithTruncatedBody(t *testing.T) {
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(panel.Close)
	a, err := NewPanelAdapter(PanelConfig{PanelURL: panel.URL, APIToken: "token"})
	require.NoError(t, err)
	_, err = a.ListZones(t.Context())
	require.ErrorIs(t, err, ErrPanelUnauthorized)
}

// panelAdapterAnswering returns an adapter whose panel answers every request
// with status and a JSON error body.
func panelAdapterAnswering(t *testing.T, status int) *PanelAdapter {
	t.Helper()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"upstream detail"}`)
	}))
	t.Cleanup(panel.Close)
	a, err := NewPanelAdapter(PanelConfig{PanelURL: panel.URL, APIToken: "token"})
	if err != nil {
		t.Fatalf("NewPanelAdapter: %v", err)
	}
	return a
}

// The access token core embeds in a DNS launch token expires long before the
// app session does. Every panel call must report that rejection as
// ErrPanelUnauthorized so the API layer can send the SPA back to the panel.
func TestPanelAdapterReportsPanelUnauthorized(t *testing.T) {
	a := panelAdapterAnswering(t, http.StatusUnauthorized)
	ctx := t.Context()
	record := RecordInput{Type: "A", Name: "www", Content: "192.0.2.10", TTL: 300}

	ops := map[string]func() error{
		"list zones":    func() error { _, err := a.ListZones(ctx); return err },
		"get zone":      func() error { _, err := a.GetZone(ctx, "zone-1"); return err },
		"list records":  func() error { _, err := a.ListRecords(ctx, "zone-1"); return err },
		"create record": func() error { _, err := a.CreateRecord(ctx, "zone-1", record); return err },
		"update record": func() error { _, err := a.UpdateRecord(ctx, "zone-1", "rec-1", record); return err },
		"delete record": func() error { return a.DeleteRecord(ctx, "zone-1", "rec-1") },
		"export zone":   func() error { _, err := a.ExportZone(ctx, "zone-1"); return err },
		"preview":       func() error { _, err := a.PreviewImport(ctx, "zone-1", "www 300 IN A 192.0.2.10"); return err },
		"import zone":   func() error { _, err := a.ImportZone(ctx, "zone-1", "www 300 IN A 192.0.2.10"); return err },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			if err := op(); !errors.Is(err, ErrPanelUnauthorized) {
				t.Fatalf("error = %v, want ErrPanelUnauthorized", err)
			}
		})
	}
}

func TestPanelAdapterKeepsOtherFailuresDistinct(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		a := panelAdapterAnswering(t, status)

		_, listErr := a.ListZones(t.Context())
		if listErr == nil || errors.Is(listErr, ErrPanelUnauthorized) {
			t.Fatalf("status %d: list error = %v, want a non-auth failure", status, listErr)
		}
		deleteErr := a.DeleteRecord(t.Context(), "zone-1", "rec-1")
		if deleteErr == nil || errors.Is(deleteErr, ErrPanelUnauthorized) {
			t.Fatalf("status %d: delete error = %v, want a non-auth failure", status, deleteErr)
		}
	}
}

func TestPanelAdapterPreviewsImport(t *testing.T) {
	const bind = "www 300 IN A 192.0.2.10"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   *ImportPreview
	}{
		{"panel with previews", http.StatusOK,
			`{"data":{"import":1,"replace":4,"skipped":[{"type":"A","name":"bad","content":"x","reason":"no"}]}}`,
			&ImportPreview{Replaces: true, Counted: true, Import: 1, Replace: 4,
				Skipped: []SkippedRecord{{Type: "A", Name: "bad", Content: "x", Reason: "no"}}}},
		{"older panel", http.StatusNotFound, "404 page not found", &ImportPreview{Replaces: true}},
		{"failing panel", http.StatusInternalServerError, `{"error":"records_list_failed"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)
				sent, _ := io.ReadAll(r.Body)
				if string(sent) != `{"bind_data":"`+bind+`"}` {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(panel.Close)
			a, err := NewPanelAdapter(PanelConfig{PanelURL: panel.URL, APIToken: "token"})
			require.NoError(t, err)
			got, err := PreviewImport(t.Context(), a, "zone-1", bind)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want == nil, err != nil)
			require.Equal(t, []string{"POST /api/account/domains/zone-1/dns/import/preview"}, paths)
		})
	}
}

// A provider that only adds records has nothing to confirm.
func TestPreviewImportWithoutReplacement(t *testing.T) {
	got, err := PreviewImport(t.Context(), &HetznerAdapter{}, "zone-1", "www 300 IN A 192.0.2.10")
	require.NoError(t, err)
	require.Equal(t, &ImportPreview{}, got)
}

func TestPanelImportChecksEmptyPreview(t *testing.T) {
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/api/account/domains/zone-1/dns/import" ||
			string(body) != `{"bind_data":"www IN A 192.0.2.1","expected_replace":0}` {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"dns_import_changed"}`)
	}))
	t.Cleanup(panel.Close)
	a := &PanelAdapter{client: panel.Client(), baseURL: panel.URL}
	_, err := ImportZone(t.Context(), a, "zone-1", "www IN A 192.0.2.1", new(int))
	require.ErrorIs(t, err, ErrImportChanged)
}
