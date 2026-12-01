package davclient

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClientRejectsEmptyBaseURL(t *testing.T) {
	_, err := NewClient(Config{})
	require.Error(t, err)
}

func TestNewClientRejectsUnsafeBaseURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{
			name: "relative",
			base: "agent.example.org:8843",
			want: "absolute http(s) URL",
		},
		{
			name: "unsupported scheme",
			base: "ftp://agent.example.org:8843",
			want: "http or https",
		},
		{
			name: "userinfo",
			base: "https://alice:s3cret@agent.example.org:8843",
			want: "must not include userinfo",
		},
		{
			name: "path",
			base: "https://agent.example.org:8843/base",
			want: "must not include path",
		},
		{
			name: "query",
			base: "https://agent.example.org:8843?token=s3cret",
			want: "must not include path",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewClient(Config{AgentBaseURL: tt.base})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "s3cret")
		})
	}
}

func TestNewClientNormalizesBaseURL(t *testing.T) {
	c, err := NewClient(Config{AgentBaseURL: " HTTPS://agent.example.org:8843/ "})
	require.NoError(t, err)
	assert.Equal(t, "https://agent.example.org:8843", c.cfg.AgentBaseURL)
}

func TestDoRequiresCredential(t *testing.T) {
	c, err := NewClient(Config{AgentBaseURL: "https://agent.example.org:8843"})
	require.NoError(t, err)
	resp, err := c.Do(context.Background(), "GET", "/dav/calendar/alice/", nil, nil)
	if resp != nil {
		defer resp.Body.Close() //nolint:errcheck
	}
	require.Error(t, err)
	require.Nil(t, resp)
	assert.Contains(t, err.Error(), "missing mailbox credential")
}

func TestDoRequiresAbsolutePath(t *testing.T) {
	c, err := NewClient(Config{AgentBaseURL: "https://agent.example.org:8843"})
	require.NoError(t, err)
	ctx := ContextWithCredential(context.Background(), Credential{Mailbox: "a@b", Password: "p"})
	resp, err := c.Do(ctx, "GET", "dav/calendar/alice/?token=s3cret", nil, nil)
	if resp != nil {
		defer resp.Body.Close() //nolint:errcheck
	}
	require.Error(t, err)
	require.Nil(t, resp)
	assert.Contains(t, err.Error(), "absolute")
	assert.Contains(t, err.Error(), "?<redacted>")
	assert.NotContains(t, err.Error(), "s3cret")
}

func TestDoInjectsBasicAuth(t *testing.T) {
	var seen *http.Request
	client := davTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	c, err := NewClient(Config{AgentBaseURL: "http://dav-agent.test", HTTPClient: client})
	require.NoError(t, err)
	ctx := ContextWithCredential(context.Background(), Credential{Mailbox: "alice@example.org", Password: "s3cret"})
	resp, err := c.Do(ctx, "GET", "/dav/calendar/alice/", nil, nil)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "ok", string(body))

	require.NotNil(t, seen)
	auth := seen.Header.Get("Authorization")
	require.True(t, strings.HasPrefix(auth, "Basic "))
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Basic "))
	require.NoError(t, err)
	assert.Equal(t, "alice@example.org:s3cret", string(decoded))
}

func TestDoBuildsRequestWithoutURLUserinfo(t *testing.T) {
	var seen *http.Request
	c, err := NewClient(Config{AgentBaseURL: "https://agent.example.org:8843"})
	require.NoError(t, err)
	c.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Clone(context.Background())
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("ok")),
			Request:    req,
		}, nil
	})

	ctx := ContextWithCredential(context.Background(), Credential{Mailbox: "alice@example.org", Password: "s3cret"})
	resp, err := c.Do(ctx, "PROPFIND", "/dav/calendar/alice@example.org/default/?sync=1", nil, nil)
	require.NoError(t, err)
	resp.Body.Close() //nolint:errcheck

	require.NotNil(t, seen)
	assert.Nil(t, seen.URL.User)
	assert.Equal(t, "agent.example.org:8843", seen.URL.Host)
	assert.Equal(t, "/dav/calendar/alice@example.org/default/", seen.URL.Path)
	assert.Equal(t, "sync=1", seen.URL.RawQuery)
}

func TestDoBuildErrorRedactsQuery(t *testing.T) {
	c, err := NewClient(Config{AgentBaseURL: "https://agent.example.org:8843"})
	require.NoError(t, err)
	ctx := ContextWithCredential(context.Background(), Credential{Mailbox: "a@b", Password: "p"})
	resp, err := c.Do(ctx, "GET", "/dav/calendar/alice/?token=s3cret%zz", nil, nil)
	if resp != nil {
		defer resp.Body.Close() //nolint:errcheck
	}
	require.Error(t, err)
	require.Nil(t, resp)
	assert.Contains(t, err.Error(), "?<redacted>")
	assert.NotContains(t, err.Error(), "s3cret")
}

func TestDoStripsClientAuthAndCookiePreservesDAVHeaders(t *testing.T) {
	var seen *http.Request
	client := davTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(context.Background())
		w.WriteHeader(http.StatusOK)
	}))

	c, err := NewClient(Config{AgentBaseURL: "http://dav-agent.test", HTTPClient: client})
	require.NoError(t, err)
	ctx := ContextWithCredential(context.Background(), Credential{Mailbox: "a@b", Password: "p"})
	hdr := http.Header{}
	hdr.Set("Authorization", "Basic NEVERLEAK")
	hdr.Set("Cookie", "session=NEVERLEAK")
	hdr.Set("Depth", "1")
	hdr.Set("If-Match", `"etag"`)
	hdr.Set("If-None-Match", "*")
	hdr.Set("Content-Type", "application/xml; charset=utf-8")
	resp, err := c.Do(ctx, "GET", "/dav/calendar/alice/", nil, hdr)
	require.NoError(t, err)
	resp.Body.Close() //nolint:errcheck

	auth := seen.Header.Get("Authorization")
	assert.NotContains(t, auth, "NEVERLEAK")
	assert.Empty(t, seen.Header.Get("Cookie"))
	assert.Equal(t, "1", seen.Header.Get("Depth"))
	assert.Equal(t, `"etag"`, seen.Header.Get("If-Match"))
	assert.Equal(t, "*", seen.Header.Get("If-None-Match"))
	assert.Equal(t, "application/xml; charset=utf-8", seen.Header.Get("Content-Type"))
}

func TestRedactPath(t *testing.T) {
	assert.Equal(t, "/dav/calendar/alice/", redactPath("/dav/calendar/alice/"))
	assert.Equal(t, "/api?<redacted>", redactPath("/api?token=secret"))
	assert.Equal(t, "/api#<redacted>", redactPath("/api#token=secret"))
	assert.Equal(t, "/api?<redacted>", redactPath("/api?token=secret#fragment"))
}

func TestRedactErrScrubsURLUserinfo(t *testing.T) {
	in := errors.New(`Get "https://alice:s3:cret@agent.example.org/dav?token=s3cret": dial tcp`)
	out := redactErr(in)
	assert.NotContains(t, out.Error(), "alice")
	assert.NotContains(t, out.Error(), "s3:cret")
	assert.NotContains(t, out.Error(), "token=s3cret")
	assert.Contains(t, out.Error(), "https://<auth>@agent.example.org/dav?<redacted>")
}

func TestRedactErrScrubsURLQueryWithoutUserinfo(t *testing.T) {
	in := errors.New(`Get "https://agent.example.org/dav?token=s3cret": dial tcp`)
	out := redactErr(in)
	assert.NotContains(t, out.Error(), "token=s3cret")
	assert.Contains(t, out.Error(), "https://agent.example.org/dav?<redacted>")
}

func TestRedactErrDoesNotTreatMailboxPathAsUserinfo(t *testing.T) {
	in := errors.New(`Get "https://agent.example.org/dav/calendar/alice@example.org/default/": dial tcp`)
	assert.Equal(t, in.Error(), redactErr(in).Error())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func davTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Body == nil {
				req.Body = http.NoBody
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Result(), nil
		}),
	}
}
