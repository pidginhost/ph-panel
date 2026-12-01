// Package corefilters is the webmail-side client for the core panel's
// service-token internal mail-filter endpoint. The webmail filter UI is
// a second front-end onto the account's stored filter set; writing
// through core (rather than the shared database directly) reuses core's
// validation and, crucially, its EventEmailUpdated reprovision path so
// the agent regenerates the managed Sieve script.
package corefilters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Filter mirrors the core panel's models.EmailFilter JSON shape.
type Filter struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Field       string `json:"field"`
	Operator    string `json:"operator"`
	Value       string `json:"value"`
	Action      string `json:"action"`
	Destination string `json:"destination,omitempty"`
}

// ValidationError is returned when core rejects the filter set (HTTP
// 422). Code is the stable machine reason (e.g.
// "email_filter_action_invalid").
type ValidationError struct {
	Code string
}

func (e *ValidationError) Error() string {
	return "corefilters: rejected: " + e.Code
}

// Client talks to /api/internal/email-accounts/{id}/filters with the
// shared service bearer token.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient builds a client for the given core base URL (scheme://host[:port])
// and shared service token. A nil http client gets a default with a
// bounded timeout.
func NewClient(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    hc,
	}
}

func (c *Client) endpoint(accountID uuid.UUID) string {
	return c.baseURL + "/api/internal/email-accounts/" + accountID.String() + "/filters"
}

// envelope matches core's httputil.RespondJSON / RespondError wrapper.
type envelope struct {
	Data  json.RawMessage `json:"data"`
	Error string          `json:"error"`
}

// filtersBody is the field both the GET response (filtersResponse) and
// the PUT response (the full email account) expose.
type filtersBody struct {
	Filters []Filter `json:"filters"`
}

// List returns the account's stored filters.
func (c *Client) List(ctx context.Context, accountID uuid.UUID) ([]Filter, error) {
	data, err := c.do(ctx, http.MethodGet, c.endpoint(accountID), nil)
	if err != nil {
		return nil, err
	}
	var body filtersBody
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("corefilters: decode list: %w", err)
	}
	return body.Filters, nil
}

// Replace writes the full desired filter set and returns the normalised
// result core stored. A nil slice clears all filters.
func (c *Client) Replace(ctx context.Context, accountID uuid.UUID, filters []Filter) ([]Filter, error) {
	if filters == nil {
		filters = []Filter{}
	}
	reqBody, err := json.Marshal(filtersBody{Filters: filters})
	if err != nil {
		return nil, fmt.Errorf("corefilters: encode request: %w", err)
	}
	data, err := c.do(ctx, http.MethodPut, c.endpoint(accountID), reqBody)
	if err != nil {
		return nil, err
	}
	var body filtersBody
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("corefilters: decode response: %w", err)
	}
	return body.Filters, nil
}

func (c *Client) do(ctx context.Context, method, url string, body []byte) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, fmt.Errorf("corefilters: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("corefilters: request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("corefilters: read response: %w", err)
	}
	var env envelope
	_ = json.Unmarshal(raw, &env) //nolint:errcheck // best effort; non-JSON bodies fall through to the status error
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return env.Data, nil
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return nil, &ValidationError{Code: env.Error}
	default:
		return nil, fmt.Errorf("corefilters: %s -> %d: %s", method, resp.StatusCode, env.Error)
	}
}
