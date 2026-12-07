package service

import (
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func hasRecord(recs []recordKey, typ, name string) bool {
	for _, r := range recs {
		if r.t == typ && r.n == name {
			return true
		}
	}
	return false
}

type recordKey struct{ t, n string }

func keysOf(recs []recordView) []recordKey {
	out := make([]recordKey, 0, len(recs))
	for _, r := range recs {
		out = append(out, recordKey{r.Type, r.Name})
	}
	return out
}

type recordView struct{ Type, Name string }

func assemble(domain, mode string, m *mailDNSResult) []recordKey {
	return assembleWithRouting(domain, models.DomainMailRoutingLocal, mode, m)
}

func assembleWithRouting(domain, mailRouting, mode string, m *mailDNSResult) []recordKey {
	recs := buildDomainMailDNS(domain, "panel.example.net", m, nil, mailRouting, mode)
	views := make([]recordView, 0, len(recs))
	for _, r := range recs {
		views = append(views, recordView{r.Type, r.Name})
	}
	return keysOf(views)
}

// TestBuildDomainMailDNS_IncludesMTASTSWhenEnabled: an active mode adds
// the mta-sts host + _mta-sts TXT to the canonical mail record set.
func TestBuildDomainMailDNS_IncludesMTASTSWhenEnabled(t *testing.T) {
	keys := assemble("example.com", "testing", &mailDNSResult{mailIPv4: "203.0.113.10"})
	if !hasRecord(keys, "TXT", "_mta-sts") {
		t.Error("missing _mta-sts TXT when mode=testing")
	}
	if !hasRecord(keys, "A", "mta-sts") {
		t.Error("missing mta-sts A when mode=testing")
	}
	// sanity: the canonical mail set is still present
	if !hasRecord(keys, "A", "mail") {
		t.Error("mail A record dropped by assembly")
	}
}

// TestBuildDomainMailDNS_OmitsMTASTSWhenNone: mode none publishes the
// usual mail set but no MTA-STS host or TXT.
func TestBuildDomainMailDNS_OmitsMTASTSWhenNone(t *testing.T) {
	keys := assemble("example.com", "none", &mailDNSResult{mailIPv4: "203.0.113.10"})
	if hasRecord(keys, "TXT", "_mta-sts") {
		t.Error("_mta-sts TXT emitted when mode=none")
	}
	if hasRecord(keys, "A", "mta-sts") {
		t.Error("mta-sts A emitted when mode=none")
	}
	if !hasRecord(keys, "A", "mail") {
		t.Error("mail A record dropped by assembly")
	}
}

func TestBuildDomainMailDNS_OmitsMTASTSWhenRemoteRouted(t *testing.T) {
	keys := assembleWithRouting("example.com", models.DomainMailRoutingRemote, "enforce", &mailDNSResult{mailIPv4: "203.0.113.10"})
	if hasRecord(keys, "TXT", "_mta-sts") {
		t.Error("_mta-sts TXT emitted for remote-routed mail")
	}
	if hasRecord(keys, "A", "mta-sts") {
		t.Error("mta-sts A emitted for remote-routed mail")
	}
	// Remote-routed mail is served elsewhere, so the panel must not
	// publish the mail host or any record that points at the node.
	for _, k := range []recordKey{{"A", "mail"}, {"MX", "@"}, {"TXT", "@"}, {"TXT", "_dmarc"}} {
		if hasRecord(keys, k.t, k.n) {
			t.Errorf("%s %s emitted for remote-routed mail", k.t, k.n)
		}
	}
}

// TestBuildDomainMailDNS_OmitsMTASTSWhenUnset: in-memory zero values
// must not advertise a policy accidentally.
func TestBuildDomainMailDNS_OmitsMTASTSWhenUnset(t *testing.T) {
	keys := assemble("example.com", "", &mailDNSResult{mailIPv4: "203.0.113.10"})
	if hasRecord(keys, "TXT", "_mta-sts") {
		t.Error("_mta-sts TXT emitted when mode is unset")
	}
	if hasRecord(keys, "A", "mta-sts") {
		t.Error("mta-sts A emitted when mode is unset")
	}
}

// TestBuildDomainMailDNS_AllowsNilMailResult: callers with no agent IP
// data still get the non-IP mail records instead of a nil dereference.
func TestBuildDomainMailDNS_AllowsNilMailResult(t *testing.T) {
	recs := buildDomainMailDNS("example.com", "panel.example.net", nil, nil, models.DomainMailRoutingLocal, "none")
	keys := make([]recordKey, 0, len(recs))
	for _, r := range recs {
		keys = append(keys, recordKey{r.Type, r.Name})
	}
	if !hasRecord(keys, "MX", "@") {
		t.Error("MX record missing with nil mail DNS result")
	}
	if hasRecord(keys, "A", "mail") {
		t.Error("mail A emitted with nil mail DNS result")
	}
}
