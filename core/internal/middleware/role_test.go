package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func withRole(r *http.Request, role string) *http.Request {
	ctx := context.WithValue(r.Context(), CtxRole, role)
	return r.WithContext(ctx)
}

func TestRequireRole_Allowed(t *testing.T) {
	tests := []struct {
		name    string
		role    string
		allowed []string
	}{
		{"owner allowed for owner", "owner", []string{"owner"}},
		{"owner allowed for owner+reseller", "owner", []string{"owner", "reseller"}},
		{"reseller allowed for owner+reseller", "reseller", []string{"owner", "reseller"}},
		{"account allowed for account", "account", []string{"account"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := RequireRole(tt.allowed...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(200)
			}))

			req := withRole(httptest.NewRequest("GET", "/", nil), tt.role)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != 200 {
				t.Fatalf("expected 200, got %d", rec.Code)
			}
		})
	}
}

func TestRequireRole_Forbidden(t *testing.T) {
	tests := []struct {
		name    string
		role    string
		allowed []string
	}{
		{"account blocked from owner", "account", []string{"owner"}},
		{"reseller blocked from owner-only", "reseller", []string{"owner"}},
		{"account blocked from owner+reseller", "account", []string{"owner", "reseller"}},
		{"empty role blocked", "", []string{"owner"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := RequireRole(tt.allowed...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("should not reach handler")
			}))

			req := withRole(httptest.NewRequest("GET", "/", nil), tt.role)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != 403 {
				t.Fatalf("expected 403, got %d", rec.Code)
			}
		})
	}
}
