// Package updater checks a configurable endpoint for a newer release of a
// desktop app. It only reports what is available; downloading and applying an
// update is the caller's job.
package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"time"
)

// checkTimeout bounds one update check. The endpoint is on a network the
// caller does not control, so a stalled response must not hang the app.
const checkTimeout = 15 * time.Second

// maxResponseBytes bounds how much of a response is buffered. A version
// document is a few hundred bytes; anything larger is a broken or hostile
// endpoint, not data worth reading.
const maxResponseBytes = 64 << 10

// VersionInfo represents the response from an update check endpoint.
type VersionInfo struct {
	Version      string `json:"version"`
	DownloadURL  string `json:"download_url"`
	Checksum     string `json:"checksum"`
	ReleaseNotes string `json:"release_notes"`
}

// Updater checks for application updates from a configurable URL.
// Desktop apps are independent of core — the CheckURL can point to any update server.
type Updater struct {
	CurrentVersion string
	CheckURL       string
	HTTPClient     *http.Client
}

// New creates an Updater. checkURL is the full base URL for version checks.
// The platform, architecture and current version are added as query
// parameters.
func New(currentVersion, checkURL string) *Updater {
	return &Updater{
		CurrentVersion: currentVersion,
		CheckURL:       checkURL,
		HTTPClient:     &http.Client{Timeout: checkTimeout},
	}
}

// Check queries the update endpoint and reports the advertised version and
// whether it differs from the running one.
func (u *Updater) Check(ctx context.Context) (*VersionInfo, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	endpoint, err := u.checkURL()
	if err != nil {
		return nil, false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, fmt.Errorf("build update check request: %w", err)
	}

	client := u.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: checkTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("update check request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("update check returned status %d", resp.StatusCode)
	}

	// One byte past the cap so a response exactly at it is still detected as
	// over rather than truncated into valid-looking JSON.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read update response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, false, fmt.Errorf("update response is larger than %d bytes", maxResponseBytes)
	}

	var info VersionInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, false, fmt.Errorf("decode update response: %w", err)
	}
	if info.Version == "" {
		return nil, false, fmt.Errorf("decode update response: version is required")
	}

	return &info, info.Version != u.CurrentVersion, nil
}

// checkURL adds the platform parameters to the configured endpoint. The
// values are caller data, so they are escaped rather than pasted in: an
// unescaped version string could otherwise add parameters of its own.
func (u *Updater) checkURL() (string, error) {
	parsed, err := url.Parse(u.CheckURL)
	if err != nil {
		return "", fmt.Errorf("parse update check URL: %w", err)
	}
	q := parsed.Query()
	q.Set("platform", runtime.GOOS)
	q.Set("arch", runtime.GOARCH)
	q.Set("current", u.CurrentVersion)
	parsed.RawQuery = q.Encode()
	return parsed.String(), nil
}
