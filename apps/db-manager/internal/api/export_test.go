package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

type failingExportAdapter struct {
	adapter.DatabaseAdapter
	written string
}

func (a failingExportAdapter) Close() error { return nil }

func (a failingExportAdapter) export(w io.Writer) error {
	if a.written != "" {
		if _, err := io.WriteString(w, a.written); err != nil {
			return err
		}
	}
	return errors.New("connection lost")
}

func (a failingExportAdapter) ExportTableCSV(_ context.Context, _, _ string, w io.Writer) error {
	return a.export(w)
}

func (a failingExportAdapter) ExportTableSQL(_ context.Context, _, _ string, w io.Writer) error {
	return a.export(w)
}

// Once rows are on the wire the status is already 200, so a later failure can
// only be shown by breaking the transfer. A complete response would save a
// partial export as if it were whole.
func TestExportFailureNeverLooksComplete(t *testing.T) {
	for _, format := range []string{"csv", "sql"} {
		for name, written := range map[string]string{"before the first row": "", "after some rows": "id,name\n1,Ada\n"} {
			t.Run(format+" "+name, func(t *testing.T) {
				store := appsdk.NewStore[adapter.DatabaseAdapter]()
				t.Cleanup(store.Close)
				router := appsdk.NewRouter(appsdk.AppConfig{Name: "db-manager", JWTSecret: "secret"}, store,
					func(map[string]any) (adapter.DatabaseAdapter, error) { return nil, errors.New("unused") },
					func(r chi.Router) {
						r.Get("/databases/{db}/tables/{table}/export/csv", HandleExportCSV)
						r.Get("/databases/{db}/tables/{table}/export/sql", HandleExportSQL)
					})
				srv := httptest.NewServer(router)
				t.Cleanup(srv.Close)
				sid := store.CreateWithPanelURLAndCSRF(failingExportAdapter{written: written}, "", "csrf")

				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/databases/shop/tables/users/export/"+format, nil)
				require.NoError(t, err)
				req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("db-manager"), Value: sid})
				resp, err := srv.Client().Do(req)
				if written != "" {
					if err == nil {
						_, err = io.ReadAll(resp.Body)
						_ = resp.Body.Close()
					}
					require.Error(t, err, "the client must see that the export is cut short")
					return
				}
				require.NoError(t, err)
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				require.NoError(t, err)
				assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
				assert.JSONEq(t, `{"error":"connection lost"}`, string(body))
				assert.Empty(t, resp.Header.Get("Content-Disposition"))
			})
		}
	}
}
