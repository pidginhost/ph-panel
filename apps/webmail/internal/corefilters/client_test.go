package corefilters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestListParsesWrappedResponseAndSendsToken(t *testing.T) {
	acct := uuid.New()
	var gotAuth, gotPath, gotMethod string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotMethod = r.Method
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"filters":[{"id":"f1","name":"Bills","enabled":true,"field":"from","operator":"contains","value":"x","action":"keep"}]}}`)
	})

	c := newHandlerClient("tok-123", handler)
	filters, err := c.List(context.Background(), acct)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(filters) != 1 || filters[0].ID != "f1" {
		t.Fatalf("unexpected filters: %+v", filters)
	}
	if gotAuth != "Bearer tok-123" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q", gotMethod)
	}
	if gotPath != "/api/internal/email-accounts/"+acct.String()+"/filters" {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestReplaceSendsFiltersAndReturnsStored(t *testing.T) {
	acct := uuid.New()
	var sent filtersBody
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %q, want PUT", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &sent)
		// Core's PUT echoes the full email account, which carries filters.
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"id":"acct","filters":[{"id":"gen-1","name":"Bills","enabled":true,"field":"from","operator":"contains","value":"x","action":"fileinto","destination":"Bills"}]}}`)
	})

	c := newHandlerClient("tok", handler)
	in := []Filter{{Name: "Bills", Enabled: true, Field: "from", Operator: "contains", Value: "x", Action: "fileinto", Destination: "Bills"}}
	out, err := c.Replace(context.Background(), acct, in)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if len(sent.Filters) != 1 || sent.Filters[0].Field != "from" {
		t.Fatalf("filters not sent: %+v", sent)
	}
	if len(out) != 1 || out[0].ID != "gen-1" {
		t.Fatalf("stored filters not returned: %+v", out)
	}
}

func TestReplaceNilClearsFilters(t *testing.T) {
	acct := uuid.New()
	var sent filtersBody
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &sent)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"filters":[]}}`)
	})

	c := newHandlerClient("tok", handler)
	out, err := c.Replace(context.Background(), acct, nil)
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if sent.Filters == nil {
		t.Fatal("nil input must be sent as an empty array, not null")
	}
	if len(out) != 0 {
		t.Fatalf("expected empty result, got %+v", out)
	}
}

func TestReplaceValidationErrorMapped(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":"email_filter_action_invalid"}`)
	})

	c := newHandlerClient("tok", handler)
	_, err := c.Replace(context.Background(), uuid.New(), []Filter{{Field: "from", Action: "teleport"}})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
	if ve.Code != "email_filter_action_invalid" {
		t.Fatalf("code = %q", ve.Code)
	}
}

func TestNon2xxIsError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"service_auth_not_configured"}`)
	})

	c := newHandlerClient("tok", handler)
	_, err := c.List(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error on 503")
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		t.Fatal("503 must not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "service_auth_not_configured") {
		t.Fatalf("error should carry the code: %v", err)
	}
}

func newHandlerClient(token string, handler http.Handler) *Client {
	return NewClient("https://core.example", token, &http.Client{
		Transport: handlerRoundTripper{handler: handler},
	})
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (t handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}
