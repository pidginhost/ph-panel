package account

import (
	"context"
	"net/http"
	"time"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
)

// accessStatCount is one key with a count, for top paths/referrers and
// status classes.
type accessStatCount struct {
	Key   string `json:"key"`
	Count uint64 `json:"count"`
}

type accessStatDay struct {
	Day      string `json:"day"`
	Requests uint64 `json:"requests"`
	Bytes    uint64 `json:"bytes"`
}

// domainAccessStats is the panel-facing shape of the agent's
// DomainAccessStatsResponse.
type domainAccessStats struct {
	TotalRequests  uint64            `json:"total_requests"`
	UniqueVisitors uint64            `json:"unique_visitors"`
	TotalBytes     uint64            `json:"total_bytes"`
	ParsedLines    uint64            `json:"parsed_lines"`
	SkippedLines   uint64            `json:"skipped_lines"`
	LogPresent     bool              `json:"log_present"`
	Truncated      bool              `json:"truncated"`
	TopPaths       []accessStatCount `json:"top_paths"`
	TopReferrers   []accessStatCount `json:"top_referrers"`
	StatusClasses  []accessStatCount `json:"status_classes"`
	PerDay         []accessStatDay   `json:"per_day"`
}

// GetDomainAccessStats returns parsed visitor analytics for a domain by
// asking the tenant's node agent to aggregate its access log.
func (h *Handler) GetDomainAccessStats(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	h.withLogClient(w, r, 60*time.Second, func(ctx context.Context, logs agentv1.LogServiceClient, tenantID string) error {
		resp, err := logs.DomainAccessStats(ctx, &agentv1.DomainAccessStatsRequest{
			TenantId: tenantID,
			Domain:   domain.Name,
			TopLimit: 10,
		})
		if err != nil {
			return err
		}
		httputil.RespondJSON(w, http.StatusOK, accessStatsToDTO(resp))
		return nil
	})
}

func accessStatsToDTO(resp *agentv1.DomainAccessStatsResponse) domainAccessStats {
	dto := domainAccessStats{
		TotalRequests:  resp.GetTotalRequests(),
		UniqueVisitors: resp.GetUniqueVisitors(),
		TotalBytes:     resp.GetTotalBytes(),
		ParsedLines:    resp.GetParsedLines(),
		SkippedLines:   resp.GetSkippedLines(),
		LogPresent:     resp.GetLogPresent(),
		Truncated:      resp.GetTruncated(),
		TopPaths:       []accessStatCount{},
		TopReferrers:   []accessStatCount{},
		StatusClasses:  []accessStatCount{},
		PerDay:         []accessStatDay{},
	}
	for _, p := range resp.GetTopPaths() {
		dto.TopPaths = append(dto.TopPaths, accessStatCount{Key: p.GetKey(), Count: p.GetCount()})
	}
	for _, ref := range resp.GetTopReferrers() {
		dto.TopReferrers = append(dto.TopReferrers, accessStatCount{Key: ref.GetKey(), Count: ref.GetCount()})
	}
	for _, c := range resp.GetStatusClasses() {
		dto.StatusClasses = append(dto.StatusClasses, accessStatCount{Key: c.GetKey(), Count: c.GetCount()})
	}
	for _, d := range resp.GetPerDay() {
		dto.PerDay = append(dto.PerDay, accessStatDay{Day: d.GetKey(), Requests: d.GetRequests(), Bytes: d.GetBytes()})
	}
	return dto
}
