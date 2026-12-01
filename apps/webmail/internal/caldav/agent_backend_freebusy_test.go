package caldav

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type freeBusyTransport struct {
	req        *http.Request
	body       []byte
	statusCode int
	header     http.Header
	respBody   string
}

func (t *freeBusyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	t.req = req
	t.body = body
	status := t.statusCode
	if status == 0 {
		status = http.StatusOK
	}
	header := t.header
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(t.respBody)),
		Request:    req,
	}, nil
}

func TestAgentBackend_ServeFreeBusyReport_ForwardsToAgentCalendarCollection(t *testing.T) {
	rt := &freeBusyTransport{
		header:   http.Header{"Content-Type": []string{"text/calendar; charset=utf-8"}},
		respBody: "BEGIN:VCALENDAR\r\nBEGIN:VFREEBUSY\r\nEND:VFREEBUSY\r\nEND:VCALENDAR\r\n",
	}
	ab, err := NewAgentBackend("https://agent.test", "/dav/calendar", WithAgentHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatalf("new backend: %v", err)
	}
	accountID := uuid.New()
	body := []byte(`<?xml version="1.0" encoding="utf-8"?>
<C:free-busy-query xmlns:C="urn:ietf:params:xml:ns:caldav">
<C:time-range start="20260101T000000Z" end="20260201T000000Z"/>
</C:free-busy-query>`)
	req := httptest.NewRequest("REPORT", "/dav/calendar/a_"+accountID.String()+"/calendars/work/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("Depth", "0")
	ctx := ContextWithAccount(req.Context(), accountID, "alice+work@example.org")
	ctx = ContextWithCredential(ctx, []byte("s3cret"))
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	ab.ServeFreeBusyReport(rec, req, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	if rt.req == nil {
		t.Fatal("agent request was not sent")
	}
	if rt.req.Method != "REPORT" {
		t.Fatalf("method = %q, want REPORT", rt.req.Method)
	}
	if got := rt.req.URL.Path; got != "/dav/calendar/alice+work@example.org/work/" {
		t.Fatalf("agent path = %q", got)
	}
	if string(rt.body) != string(body) {
		t.Fatalf("agent body = %q, want %q", string(rt.body), string(body))
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice+work@example.org:s3cret"))
	if got := rt.req.Header.Get("Authorization"); got != wantAuth {
		t.Fatalf("Authorization = %q, want %q", got, wantAuth)
	}
	if got := rt.req.Header.Get("Content-Type"); got != "application/xml" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rt.req.Header.Get("Depth"); got != "0" {
		t.Fatalf("Depth = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/calendar; charset=utf-8" {
		t.Fatalf("response Content-Type = %q", got)
	}
	if !strings.Contains(rec.Body.String(), "BEGIN:VFREEBUSY") {
		t.Fatalf("response body not copied: %q", rec.Body.String())
	}
}

func TestAgentBackend_ServeFreeBusyReport_RedactsAgentErrorBody(t *testing.T) {
	rt := &freeBusyTransport{
		statusCode: http.StatusInternalServerError,
		respBody:   "upstream secret",
	}
	ab, err := NewAgentBackend("https://agent.test", "/dav/calendar", WithAgentHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatalf("new backend: %v", err)
	}
	accountID := uuid.New()
	req := httptest.NewRequest("REPORT", "/dav/calendar/a_"+accountID.String()+"/calendars/work/", strings.NewReader("<free-busy-query/>"))
	ctx := ContextWithAccount(req.Context(), accountID, "u@example.org")
	ctx = ContextWithCredential(ctx, []byte("pw"))
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	ab.ServeFreeBusyReport(rec, req, []byte("<free-busy-query/>"))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "upstream secret") {
		t.Fatalf("response leaked upstream body: %q", rec.Body.String())
	}
}
