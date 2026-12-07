package account

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func TestDomainPHPVersionRoutesEnforceAPITokenScopes(t *testing.T) {
	router := chi.NewRouter()
	(&Handler{}).Routes(router)

	tests := []struct {
		name   string
		method string
		scopes []string
	}{
		{name: "read rejects unrelated scope", method: http.MethodGet, scopes: []string{"files:read"}},
		{name: "write rejects read-only scope", method: http.MethodPut, scopes: []string{"account:read"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/domains/7484e4c2-7c10-4e79-94fa-f0cc04870c18/php-version", nil)
			ctx := context.WithValue(req.Context(), mw.CtxAuthMethod, mw.AuthMethodAPIToken)
			ctx = context.WithValue(ctx, mw.CtxAPITokenScopes, tt.scopes)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
			}
		})
	}
}
