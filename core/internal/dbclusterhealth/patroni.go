// Package dbclusterhealth polls each Patroni HA cluster's REST API on a
// cadence and caches per-member role/state/lag in db_cluster_members for
// the admin UI. It is observability only: DDL routing never trusts these
// cached values — the agent's local leader-guard decides who runs DDL.
package dbclusterhealth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MemberStatus is one member's status as reported by Patroni's REST
// /cluster endpoint. Role is the raw Patroni role (leader, replica,
// sync_standby, standby_leader); callers fold it to the leader/replica
// column vocabulary. LagBytes is nil when Patroni reports the lag as
// "unknown" or omits it (the leader reports 0).
type MemberStatus struct {
	Name     string
	Role     string
	State    string
	LagBytes *int64
}

// patroniCluster mirrors the subset of GET /cluster we consume.
type patroniCluster struct {
	Members []patroniMember `json:"members"`
}

type patroniMember struct {
	Name  string `json:"name"`
	Role  string `json:"role"`
	State string `json:"state"`
	// Lag is an integer byte count for replicas, 0 for the leader, or
	// the string "unknown" when Patroni cannot determine it — so it must
	// be decoded leniently.
	Lag json.RawMessage `json:"lag"`
}

// PatroniClient polls Patroni REST endpoints. The zero value is not
// usable; build one with NewPatroniClient.
type PatroniClient struct {
	http *http.Client
}

// NewPatroniClient returns a client with the given per-request timeout.
// Patroni REST GET /cluster is read-only and unauthenticated; it lives
// on the DB VLAN, so plain HTTP is used.
func NewPatroniClient(timeout time.Duration) *PatroniClient {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &PatroniClient{http: &http.Client{Timeout: timeout}}
}

// Poll fetches restURL's /cluster view and returns every member it
// reports. restURL is the Patroni REST base (e.g. http://10.0.0.11:8008);
// any trailing slash is trimmed before /cluster is appended.
func (c *PatroniClient) Poll(ctx context.Context, restURL string) ([]MemberStatus, error) {
	base := strings.TrimRight(strings.TrimSpace(restURL), "/")
	if base == "" {
		return nil, fmt.Errorf("patroni: empty rest url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/cluster", nil)
	if err != nil {
		return nil, fmt.Errorf("patroni: build request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("patroni: get %s/cluster: %w", base, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("patroni: %s/cluster returned %d", base, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("patroni: read body: %w", err)
	}
	return parsePatroniCluster(body)
}

// parsePatroniCluster decodes a /cluster response into MemberStatus.
// Split out so it can be tested without a live server.
func parsePatroniCluster(body []byte) ([]MemberStatus, error) {
	var pc patroniCluster
	if err := json.Unmarshal(body, &pc); err != nil {
		return nil, fmt.Errorf("patroni: decode /cluster: %w", err)
	}
	out := make([]MemberStatus, 0, len(pc.Members))
	for _, m := range pc.Members {
		out = append(out, MemberStatus{
			Name:     m.Name,
			Role:     m.Role,
			State:    m.State,
			LagBytes: parseLag(m.Lag),
		})
	}
	return out, nil
}

// parseLag returns the lag as *int64 when it is a non-negative JSON
// number, or nil when it is absent, null, negative, or the string
// "unknown".
func parseLag(raw json.RawMessage) *int64 {
	if len(raw) == 0 {
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n < 0 {
			return nil
		}
		return &n
	}
	return nil
}
