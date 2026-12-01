package dbclusterhealth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParsePatroniCluster(t *testing.T) {
	body := []byte(`{"members":[
		{"name":"pg1","role":"leader","state":"running","lag":0},
		{"name":"pg2","role":"replica","state":"streaming","lag":2048},
		{"name":"pg3","role":"sync_standby","state":"streaming","lag":"unknown"},
		{"name":"pg4","role":"replica","state":"stopped"},
		{"name":"pg5","role":"replica","state":"streaming","lag":-1}
	]}`)
	got, err := parsePatroniCluster(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("want 5 members, got %d", len(got))
	}
	if got[0].Role != "leader" || got[0].State != "running" || got[0].LagBytes == nil || *got[0].LagBytes != 0 {
		t.Fatalf("leader parsed wrong: %+v", got[0])
	}
	if got[1].LagBytes == nil || *got[1].LagBytes != 2048 {
		t.Fatalf("replica lag wrong: %+v", got[1])
	}
	if got[2].Role != "sync_standby" || got[2].LagBytes != nil {
		t.Fatalf("sync_standby unknown lag must be nil: %+v", got[2])
	}
	if got[3].LagBytes != nil {
		t.Fatalf("absent lag must be nil: %+v", got[3])
	}
	if got[4].LagBytes != nil {
		t.Fatalf("negative lag must be nil: %+v", got[4])
	}
}

func TestPatroniClientPoll(t *testing.T) {
	c := NewPatroniClient(2 * time.Second)
	var seenURL string
	c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenURL = req.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"members":[{"name":"pg1","role":"leader","state":"running","lag":0}]}`)),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}

	// Trailing slash must be tolerated.
	got, err := c.Poll(context.Background(), "http://patroni.test:8008/")
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if seenURL != "http://patroni.test:8008/cluster" {
		t.Fatalf("polled URL = %q, want Patroni /cluster", seenURL)
	}
	if len(got) != 1 || got[0].Name != "pg1" || got[0].Role != "leader" {
		t.Fatalf("unexpected poll result: %+v", got)
	}
}

func TestPatroniClientPollNon200(t *testing.T) {
	c := NewPatroniClient(2 * time.Second)
	c.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader("boom")),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}
	if _, err := c.Poll(context.Background(), "http://patroni.test:8008"); err == nil {
		t.Fatal("expected error on non-200")
	}
}

func TestPatroniClientPollEmptyURL(t *testing.T) {
	c := NewPatroniClient(2 * time.Second)
	if _, err := c.Poll(context.Background(), "  "); err == nil {
		t.Fatal("expected error on empty url")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
