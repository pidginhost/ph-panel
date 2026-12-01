package carddav

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSanitizeServerErrorsHidesInternalBody(t *testing.T) {
	h := sanitizeServerErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "carddav: database DSN leaked", http.StatusInternalServerError)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dav/contacts", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if strings.Contains(rec.Body.String(), "database DSN") {
		t.Fatalf("server error body leaked backend detail: %q", rec.Body.String())
	}
	if got, want := rec.Body.String(), "Internal Server Error\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestSanitizeServerErrorsPreservesClientErrorBody(t *testing.T) {
	h := sanitizeServerErrors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "addressbook not found", http.StatusNotFound)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dav/contacts", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if !strings.Contains(rec.Body.String(), "addressbook not found") {
		t.Fatalf("client error body was not preserved: %q", rec.Body.String())
	}
}
