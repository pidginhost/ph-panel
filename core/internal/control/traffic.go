package control

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type exactUsageWriter interface {
	UpdateTraffic(context.Context, uuid.UUID, uuid.UUID, models.Traffic) error
}

var trafficHost = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,251}[a-z0-9]$`)

func parseTraffic(m map[string]string) (models.Traffic, bool) {
	r := models.Traffic{Month: m["bandwidth_month"]}
	if _, err := time.Parse("2006-01", r.Month); err != nil {
		return r, false
	}
	var err error
	if r.Bytes, err = strconv.ParseInt(m["bandwidth_used_bytes"], 10, 64); err != nil || r.Bytes < 0 {
		return r, false
	}
	if r.PreviousBytes, err = strconv.ParseInt(m["bandwidth_previous_bytes"], 10, 64); err != nil || r.PreviousBytes < 0 {
		return r, false
	}
	raw := m["bandwidth_sites"]
	// Decoding null directly into int64 silently turns it into zero.
	var sites map[string]*int64
	if len(raw) > 20<<10 || json.Unmarshal([]byte(raw), &sites) != nil || sites == nil || len(sites) > 64 {
		return r, false
	}
	left := r.Bytes
	r.Sites = make(map[string]int64, len(sites))
	for host, n := range sites {
		if !trafficHost.MatchString(host) || n == nil || *n < 0 || *n > left {
			return r, false
		}
		r.Sites[host] = *n
		left -= *n
	}
	return r, true
}
