package updater

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The check runs against a network the caller does not control, so the
// default client has to give up rather than hang a desktop app forever.
func TestNewSetsRequestTimeout(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")

	if u.HTTPClient.Timeout != checkTimeout {
		t.Fatalf("HTTPClient.Timeout = %v, want %v", u.HTTPClient.Timeout, checkTimeout)
	}
	if u.HTTPClient.Timeout <= 0 {
		t.Fatal("the default update client must have a timeout")
	}
}

// A version string is caller data, so it belongs in the query as an escaped
// parameter, not pasted into the URL where it can add parameters of its own.
func TestCheckEscapesQueryParameters(t *testing.T) {
	var got url.Values
	u := New("1.0.0&admin=1", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.Query()
		return jsonResponse(http.StatusOK, VersionInfo{Version: "2.0.0"}), nil
	})
	if _, _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got.Get("current") != "1.0.0&admin=1" {
		t.Fatalf("current = %q, want the version verbatim in one parameter", got.Get("current"))
	}
	if got.Get("admin") != "" {
		t.Fatal("the version must not be able to add query parameters")
	}
}

func TestCheckReportsAnUpdateWhenVersionsDiffer(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, VersionInfo{Version: "2.0.0", DownloadURL: "https://example.com/2.0.0"}), nil
	})

	info, available, err := u.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !available || info.Version != "2.0.0" {
		t.Fatalf("Check = (%+v, %v), want the 2.0.0 update reported", info, available)
	}
}

func TestCheckReportsNoUpdateForTheCurrentVersion(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, VersionInfo{Version: "1.0.0"}), nil
	})

	_, available, err := u.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if available {
		t.Fatal("Check must not report an update for the running version")
	}
}

// The update endpoint is not trusted to bound its own response.
func TestCheckRejectsOversizedResponse(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(*http.Request) (*http.Response, error) {
		body := `{"version":"2.0.0","release_notes":"` + strings.Repeat("a", maxResponseBytes+16) + `"}`
		return response(http.StatusOK, body), nil
	})

	if _, _, err := u.Check(context.Background()); err == nil {
		t.Fatal("Check must reject an oversized response")
	}
}

func TestCheckHonoursContextCancellationWithClientWithoutTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})

	if _, _, err := u.Check(ctx); err == nil {
		t.Fatal("Check must fail once its context is done")
	}
}

func TestCheckRejectsNonOKStatus(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(*http.Request) (*http.Response, error) {
		return response(http.StatusServiceUnavailable, ""), nil
	})

	if _, _, err := u.Check(context.Background()); err == nil {
		t.Fatal("Check must fail on a non-200 response")
	}
}

func TestCheckRejectsMissingVersion(t *testing.T) {
	u := New("1.0.0", "https://updates.example.com/check")
	u.HTTPClient = clientFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, VersionInfo{}), nil
	})

	if _, _, err := u.Check(context.Background()); err == nil {
		t.Fatal("Check must reject a response without a version")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func clientFunc(fn roundTripFunc) *http.Client {
	return &http.Client{Transport: fn}
}

func jsonResponse(status int, value any) *http.Response {
	var body strings.Builder
	_ = json.NewEncoder(&body).Encode(value)
	return response(status, body.String())
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}
