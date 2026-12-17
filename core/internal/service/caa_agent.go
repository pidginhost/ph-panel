package service

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

func agentSupportsCAA(version string) bool {
	return semver.Compare("v"+strings.TrimPrefix(strings.TrimSpace(version), "v"), "v1.3.0") >= 0
}

// Check the actual destination, including bootstrap and migration pushes.
// A zone may already contain tenant records or have been seeded before
// placement. Older agents reject the entire zone if any CAA reaches them.
func caaForAgent(req *agentv1.ChangeRequest, version func() (string, error)) (*agentv1.ChangeRequest, error) {
	isCAA := func(rec *agentv1.DNSRecord) bool { return dnsRecordType(rec.GetType()) == "CAA" }
	hasCAA := func(d *agentv1.Domain) bool { return slices.ContainsFunc(d.GetDnsRecords(), isCAA) }
	if !hasCAA(req.GetDomain()) && !slices.ContainsFunc(req.GetTenant().GetDomains(), hasCAA) {
		return req, nil
	}
	v, err := version()
	if err != nil {
		return nil, fmt.Errorf("read DNS agent version: %w", err)
	}
	supported := agentSupportsCAA(v)
	prepare := func(d *agentv1.Domain) {
		if !supported {
			d.DnsRecords = slices.DeleteFunc(d.DnsRecords, isCAA)
			return
		}
		// Knot prepends every owner except @ to the zone. Use the same
		// relative owner as the policy planner, including for absolute names.
		for _, r := range d.DnsRecords {
			if isCAA(r) {
				r.Type = "CAA"
				r.Name = zoneOwner(r.Name, d.Name)
			}
		}
	}
	// Retries and other destinations still need the original request.
	out := proto.CloneOf(req)
	if d := out.GetDomain(); d != nil {
		prepare(d)
	}
	for _, d := range out.GetTenant().GetDomains() {
		prepare(d)
	}
	return out, nil
}
