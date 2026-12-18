package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestSavedLogoFrame(t *testing.T) {
	brand := &models.WhitelabelSettings{ID: uuid.New(), UserID: uuid.New(), LogoURL: "https://cdn.example/brand.svg?a=1&b=2", ContactEmail: "private@example.net"}
	path := logoFrameURL(brand)
	require.NotEmpty(t, path)
	r := chi.NewRouter()
	r.Use(mw.SecurityHeaders)
	r.Get("/api/branding/logo/{brand}/{version}", logoFrame(func(ctx context.Context, id uuid.UUID) (*models.WhitelabelSettings, error) {
		if id == brand.ID {
			return brand, nil
		}
		return nil, nil
	}))
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	rec := get(path)
	require.Equal(t, 200, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Security-Policy"), "img-src https://cdn.example;")
	require.Contains(t, rec.Header().Get("Content-Security-Policy"), "default-src 'none'")
	require.Equal(t, "SAMEORIGIN", rec.Header().Get("X-Frame-Options"))
	require.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Contains(t, rec.Body.String(), `src="https://cdn.example/brand.svg?a=1&amp;b=2"`)
	require.NotContains(t, rec.Body.String(), brand.ContactEmail)
	require.NotContains(t, rec.Body.String(), "<script")
	for _, bad := range []string{strings.Replace(path, brand.ID.String(), uuid.NewString(), 1), path + "0", path[:len(path)-1], "/api/branding/logo/bad/bad"} {
		require.Equal(t, 404, get(bad).Code)
	}
	brand.LogoURL = "https://cdn.example/new.svg"
	require.Equal(t, 404, get(path).Code)
	for _, raw := range []string{"", "http://cdn.example/a", "//cdn.example/a", "https://user:pass@example.org", "https://*.example/", "https://example.org;bad/", "https://example.org\n/", "javascript:alert(1)", "data:text/html,test", "https://127.0.0.1/a", "https://localhost/a", "https://cdn.example:8080/a", strings.Repeat("x", 8192)} {
		brand.LogoURL = raw
		require.Empty(t, logoFrameURL(brand), raw)
	}
}
