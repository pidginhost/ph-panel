package admin

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Every status but healthy and empty names what is wrong, whatever
// combination of agent report, apply result and zone rows produced it.
func TestDNSNodeStatusAlwaysNamesTheProblem(t *testing.T) {
	now := time.Now()
	const staleAfter = 30 * time.Second
	fresh := &models.NodeHealth{ReceivedAt: now}
	applies := []*service.DNSClusterApplyStatus{
		nil,
		{State: "idle"},
		{State: "applied"},
		{State: "conflicts"},
		{State: "failed"},
		{State: "rejected"},
		{State: "blocked"},
		{State: "sending"},
		{State: "applied", Incompatible: true},
	}
	identities := []*models.NodeDNSIdentity{nil, {State: "stale", ReportedAt: now.Add(-time.Hour)}}
	for _, s := range []string{
		models.DNSIdentityStateReady, models.DNSIdentityStateDegraded, models.DNSIdentityStateConfiguring,
		models.DNSIdentityStateBlocked, models.DNSIdentityStatePrerequisitesMissing,
		models.DNSIdentityStateInvalid, models.DNSIdentityStateUnavailable, models.DNSIdentityStateStandalone,
	} {
		identities = append(identities, &models.NodeDNSIdentity{State: s, ReportedAt: now})
	}
	zoneSets := [][]service.DNSClusterZoneHealth{nil}
	for _, s := range []string{service.DNSZoneHealthEqual, service.DNSZoneHealthBehind, service.DNSZoneHealthAhead,
		service.DNSZoneHealthMissing, service.DNSZoneHealthExpired, service.DNSZoneHealthUnknown} {
		zoneSets = append(zoneSets, []service.DNSClusterZoneHealth{{Zone: "a.example.com", State: s}})
	}
	var many []service.DNSClusterZoneHealth
	for i := range 5 {
		many = append(many, service.DNSClusterZoneHealth{Zone: fmt.Sprintf("z%d.example.com", i), State: service.DNSZoneHealthUnknown})
	}
	zoneSets = append(zoneSets, many)
	extras := []func(n *DNSNodeHealth){
		func(*DNSNodeHealth) {},
		func(n *DNSNodeHealth) { n.TransfersInterruptedBy = []uuid.UUID{uuid.New()} },
		func(n *DNSNodeHealth) {
			n.PendingDeletions = []service.DNSClusterPendingDeletion{{Zone: "gone.example.com", LastError: "agent unreachable"}}
		},
	}
	for _, apply := range applies {
		for _, identity := range identities {
			for _, zones := range zoneSets {
				for i, extra := range extras {
					n := &DNSNodeHealth{Node: models.Node{AgentURL: "https://192.0.2.1:9090"}, Apply: apply, Zones: zones}
					extra(n)
					status, reason := dnsNodeStatus(n, identity, fresh, now, staleAfter)
					if status == "healthy" || status == "empty" {
						continue
					}
					assert.NotEmpty(t, reason, "status %s: apply %+v, identity %+v, zones %+v, extra %d", status, apply, identity, zones, i)
				}
			}
		}
	}
}

func TestDNSNodeStatusNamesFailingZones(t *testing.T) {
	now := time.Now()
	n := func(zones ...service.DNSClusterZoneHealth) *DNSNodeHealth {
		return &DNSNodeHealth{Node: models.Node{AgentURL: "https://192.0.2.1:9090"}, Zones: zones}
	}
	z := func(name, state string) service.DNSClusterZoneHealth {
		return service.DNSClusterZoneHealth{Zone: name, State: state}
	}
	beat := &models.NodeHealth{ReceivedAt: now}
	for _, tc := range []struct {
		name   string
		node   *DNSNodeHealth
		status string
		reason string
	}{
		{"one unknown zone", n(z("ok.example.com", "equal"), z("d17.example.com", "unknown")), "degraded",
			"zone d17.example.com unknown on this node"},
		{"several zones", n(z("a.example.com", "behind"), z("b.example.com", "unknown"), z("c.example.com", "ahead"),
			z("d.example.com", "unknown"), z("e.example.com", "equal")), "degraded",
			"4 zones not in sync on this node: a.example.com behind, b.example.com unknown, c.example.com ahead, and 1 more"},
		{"missing beats unknown", n(z("a.example.com", "unknown"), z("b.example.com", "missing")), "error",
			"zone b.example.com missing on this node"},
		{"missing and expired", n(z("a.example.com", "expired"), z("b.example.com", "missing")), "error",
			"2 zones missing or expired on this node: a.example.com expired, b.example.com missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, reason := dnsNodeStatus(tc.node, nil, beat, now, time.Minute)
			assert.Equal(t, tc.status, status)
			assert.Equal(t, tc.reason, reason)
		})
	}
}
