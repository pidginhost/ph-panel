package service_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// TestMirror_FetchPopulatesCache serves a canned versions.json
// through an in-memory transport, runs one Run-iteration
// equivalent (calling refresh via Run with a tight ctx), and
// verifies List + Latest return the expected entries.
func TestMirror_FetchPopulatesCache(t *testing.T) {
	body := `{
		"channel": "stable",
		"package": "phpanel-agent",
		"versions": [
			{"version": "0.8.2", "released_at": "2026-04-30T10:00:00Z", "sha256": "abc", "severity": "regular"},
			{"version": "0.8.1", "released_at": "2026-04-15T10:00:00Z", "sha256": "def", "severity": "regular"}
		]
	}`
	client := mirrorTestClient(func(r *http.Request) (int, string) {
		if r.URL.Path != "/apt/stable/versions.json" {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, body
	})

	m := service.NewMirrorService("http://mirror.test", "apt", nil).WithClient(client)
	m.Interval = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go m.Run(ctx, "stable")

	require.Eventually(t, func() bool {
		_, err := m.List("stable")
		return err == nil
	}, time.Second, 10*time.Millisecond)

	got, err := m.List("stable")
	require.NoError(t, err)
	require.Len(t, got.Versions, 2)
	assert.Equal(t, "0.8.2", got.Versions[0].Version)

	latest, err := m.Latest("stable")
	require.NoError(t, err)
	assert.Equal(t, "0.8.2", latest.Version)
}

// TestMirror_DefaultBaseReadsAgentTree pins where the panel looks for
// versions.json by default: the agent package tree the release pipeline
// publishes under /phpanel on the mirror host.
func TestMirror_DefaultBaseReadsAgentTree(t *testing.T) {
	var got atomic.Value
	client := mirrorTestClient(func(r *http.Request) (int, string) {
		got.Store(r.URL.String())
		return http.StatusOK, `{"channel":"beta","package":"phpanel-agent","versions":[{"version":"1.0.0~rc.1"}]}`
	})
	m := service.NewMirrorService(service.DefaultMirrorBaseURL, "apt", nil).WithClient(client)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go m.Run(ctx, "beta")

	require.Eventually(t, func() bool {
		_, err := m.List("beta")
		return err == nil
	}, time.Second, 10*time.Millisecond)
	assert.Equal(t, "https://mirrors.pidginhost.com/phpanel/apt/beta/versions.json", got.Load())
}

// TestMirror_NotFoundClearsCache verifies a channel that returns
// 404 doesn't keep serving stale data after a previous good
// fetch. Edge case for "operator deleted the beta channel."
func TestMirror_NotFoundClearsCache(t *testing.T) {
	var serveBody atomic.Bool
	client := mirrorTestClient(func(r *http.Request) (int, string) {
		if r.URL.Path != "/apt/beta/versions.json" || !serveBody.Load() {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, `{"channel":"beta","versions":[{"version":"0.9.0-beta","released_at":"2026-05-01T00:00:00Z","sha256":"x","severity":"regular"}]}`
	})

	m := service.NewMirrorService("http://mirror.test", "apt", nil).WithClient(client)
	m.Interval = 25 * time.Millisecond

	// First: 404 → cache stays empty, ErrChannelNotFound.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	go m.Run(ctx, "beta")
	<-ctx.Done()
	cancel()
	_, err := m.List("beta")
	assert.ErrorIs(t, err, service.ErrChannelNotFound)

	// Then: serve real data → cache populates.
	serveBody.Store(true)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	go m.Run(ctx2, "beta")
	require.Eventually(t, func() bool {
		_, err := m.List("beta")
		return err == nil
	}, time.Second, 10*time.Millisecond)
	cancel2()

	// Then: serve 404 again → cache clears.
	serveBody.Store(false)
	ctx3, cancel3 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	go m.Run(ctx3, "beta")
	require.Eventually(t, func() bool {
		_, err := m.List("beta")
		return err == service.ErrChannelNotFound
	}, time.Second, 10*time.Millisecond)
	cancel3()
}

// TestMirror_TransientFailureKeepsCache: if the mirror briefly
// errors after a successful fetch, the cache stays serving the
// last-good list. SPA gets stale-but-valid data instead of
// "no versions" during a CDN blip.
func TestMirror_TransientFailureKeepsCache(t *testing.T) {
	var hits atomic.Int64
	client := mirrorTestClient(func(r *http.Request) (int, string) {
		if r.URL.Path != "/apt/stable/versions.json" {
			return http.StatusNotFound, ""
		}
		if hits.Add(1) == 1 {
			return http.StatusOK, `{"channel":"stable","versions":[{"version":"0.8.2","released_at":"2026-04-30T10:00:00Z","sha256":"abc","severity":"regular"}]}`
		}
		return http.StatusInternalServerError, ""
	})

	m := service.NewMirrorService("http://mirror.test", "apt", nil).WithClient(client)
	m.Interval = 25 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	go m.Run(ctx, "stable")

	require.Eventually(t, func() bool {
		_, err := m.List("stable")
		return err == nil
	}, time.Second, 10*time.Millisecond)

	// Wait for at least one failed re-fetch tick.
	time.Sleep(100 * time.Millisecond)

	// Cache still serves the original good entry despite later
	// 500s; "stale but valid" is the contract.
	got, err := m.List("stable")
	require.NoError(t, err)
	require.Len(t, got.Versions, 1)
	assert.Equal(t, "0.8.2", got.Versions[0].Version)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func mirrorTestClient(handler func(*http.Request) (int, string)) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			status, body := handler(r)
			return &http.Response{
				StatusCode: status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}),
	}
}
