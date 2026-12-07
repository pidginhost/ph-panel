package domainname

import (
	"errors"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
)

func TestNormalizeAcceptsHostnames(t *testing.T) {
	cases := map[string]string{
		"example.com":                    "example.com",
		"Example.COM":                    "example.com",
		"  shop.Example.com.  ":          "shop.example.com",
		"bücher.example":                 "xn--bcher-kva.example",
		"bücher.example。":                "xn--bcher-kva.example",
		"xn--bcher-kva.example":          "xn--bcher-kva.example",
		"a-b.c-d.example.org":            "a-b.c-d.example.org",
		"1example.com":                   "1example.com",
		"site.test":                      "site.test",
		"example.xn--p1ai":               "example.xn--p1ai",
		strings.Repeat("a", 63) + ".com": strings.Repeat("a", 63) + ".com",
	}
	for in, want := range cases {
		got, err := Normalize(in)
		if err != nil {
			t.Errorf("Normalize(%q) error = %v, want %q", in, err, want)
			continue
		}
		if got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeRejectsInvalidNames(t *testing.T) {
	longName := strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com" // 259 octets
	for _, in := range []string{
		"",
		"   ",
		".",
		"com",
		"intranet",
		"example..com",
		"example.com..",
		"example.com。.",
		".example.com",
		"-example.com",
		"example-.com",
		"exa_mple.com",
		"exa mple.com",
		"example.com/path",
		"user@example.com",
		"*.example.com",
		"example.com:443",
		strings.Repeat("a", 64) + ".com",
		longName,
		"192.0.2.10",
		"example.123",
		"ab--cd.example.com",
		"xn--invalid-punycode-.example",
	} {
		if got, err := Normalize(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("Normalize(%q) = %q, %v; want ErrInvalid", in, got, err)
		}
	}
}

func TestNormalizeRejectsReservedTLDs(t *testing.T) {
	for _, in := range []string{
		"localhost",
		"LocalHost.",
		"app.localhost",
		"printer.local",
		"host.localdomain",
		"db.internal",
		"metadata.google.internal",
		"router.home.arpa",
		"10.in-addr.arpa",
		"site.invalid",
		"hidden.onion",
		"name.alt",
	} {
		if got, err := Normalize(in); !errors.Is(err, ErrReserved) {
			t.Errorf("Normalize(%q) = %q, %v; want ErrReserved", in, got, err)
		}
	}
}

func TestCovers(t *testing.T) {
	hosts := []string{"panel.example.net", "node1.hosting.example.net"}
	for name, want := range map[string]bool{
		"panel.example.net":             true,
		"x.panel.example.net":           true,
		"node1.hosting.example.net":     true,
		"a.b.node1.hosting.example.net": true,
		"example.net":                   false,
		"otherpanel.example.net":        false,
		"hosting.example.net":           false,
	} {
		if got := Covers(hosts, name); got != want {
			t.Errorf("Covers(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestAncestors(t *testing.T) {
	got := Ancestors("a.b.example.com")
	want := []string{"b.example.com", "example.com"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Ancestors = %v, want %v", got, want)
	}
	if got := Ancestors("example.com"); len(got) != 0 {
		t.Fatalf("Ancestors(example.com) = %v, want none", got)
	}
}

// The derivation of the cap lives in the service package, next to the
// record builders: TestMaxZoneNameLengthFitsGeneratedNames.
func TestCheckZoneName(t *testing.T) {
	if MaxZoneNameLength != 234 {
		t.Fatalf("MaxZoneNameLength = %d, want 234", MaxZoneNameLength)
	}
	if err := CheckZoneName(domainnametest.OfLength("zone", 234)); err != nil {
		t.Fatalf("234 characters: %v", err)
	}
	if err := CheckZoneName(domainnametest.OfLength("zone", 235)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("235 characters: error = %v, want ErrTooLong", err)
	}
}

func TestCheckZoneNameUsesDNSRepresentation(t *testing.T) {
	name := domainnametest.OfLength("zone", MaxZoneNameLength)
	if err := CheckZoneName(name + "."); err != nil {
		t.Fatalf("absolute name at the limit: %v", err)
	}
	// A short UTF-8 input can expand beyond the zone cap in DNS.
	raw := "\u00e9" + domainnametest.OfLength("zone", 230)[1:]
	canonical, err := Normalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxZoneNameLength || len(canonical) <= MaxZoneNameLength {
		t.Fatalf("fixture must expand beyond the limit: raw=%d canonical=%d", len(raw), len(canonical))
	}
	if err := CheckZoneName(raw); !errors.Is(err, ErrTooLong) {
		t.Fatalf("expanded name: got %v, want ErrTooLong", err)
	}
}
