package account

import (
	"encoding/json"
	"strings"
	"testing"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

func TestAccessStatsToDTOMapsAgentResponse(t *testing.T) {
	dto := accessStatsToDTO(&agentv1.DomainAccessStatsResponse{
		TotalRequests:  123,
		UniqueVisitors: 45,
		TotalBytes:     6789,
		ParsedLines:    130,
		SkippedLines:   7,
		LogPresent:     true,
		Truncated:      true,
		TopPaths: []*agentv1.AccessStatCount{
			{Key: "/index.html", Count: 77},
		},
		TopReferrers: []*agentv1.AccessStatCount{
			{Key: "https://example.net/", Count: 12},
		},
		StatusClasses: []*agentv1.AccessStatCount{
			{Key: "2xx", Count: 99},
		},
		PerDay: []*agentv1.AccessStatBandwidth{
			{Key: "2026-06-15", Requests: 21, Bytes: 2048},
		},
	})

	if dto.TotalRequests != 123 ||
		dto.UniqueVisitors != 45 ||
		dto.TotalBytes != 6789 ||
		dto.ParsedLines != 130 ||
		dto.SkippedLines != 7 ||
		!dto.LogPresent ||
		!dto.Truncated {
		t.Fatalf("scalar fields were not mapped: %#v", dto)
	}
	if len(dto.TopPaths) != 1 || dto.TopPaths[0] != (accessStatCount{Key: "/index.html", Count: 77}) {
		t.Fatalf("top paths were not mapped: %#v", dto.TopPaths)
	}
	if len(dto.TopReferrers) != 1 || dto.TopReferrers[0] != (accessStatCount{Key: "https://example.net/", Count: 12}) {
		t.Fatalf("top referrers were not mapped: %#v", dto.TopReferrers)
	}
	if len(dto.StatusClasses) != 1 || dto.StatusClasses[0] != (accessStatCount{Key: "2xx", Count: 99}) {
		t.Fatalf("status classes were not mapped: %#v", dto.StatusClasses)
	}
	if len(dto.PerDay) != 1 || dto.PerDay[0] != (accessStatDay{Day: "2026-06-15", Requests: 21, Bytes: 2048}) {
		t.Fatalf("per-day stats were not mapped: %#v", dto.PerDay)
	}
}

func TestAccessStatsToDTOUsesEmptyArraysForNilResponse(t *testing.T) {
	dto := accessStatsToDTO(nil)
	body, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal dto: %v", err)
	}
	encoded := string(body)
	for _, want := range []string{
		`"top_paths":[]`,
		`"top_referrers":[]`,
		`"status_classes":[]`,
		`"per_day":[]`,
	} {
		if !strings.Contains(encoded, want) {
			t.Fatalf("expected %s in %s", want, encoded)
		}
	}
}
