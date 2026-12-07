package pidginhost

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"

	pidginhostsdk "github.com/pidginhost/sdk-go"
)

func TestMapStatus_KnownValues(t *testing.T) {
	cases := map[string]provider.State{
		"creating":     provider.StateProvisioning,
		"BUILDING":     provider.StateProvisioning,
		"provisioning": provider.StateProvisioning,
		"starting":     provider.StateProvisioning,
		"active":       provider.StateRunning,
		"running":      provider.StateRunning,
		"stopped":      provider.StateStopped,
		"off":          provider.StateStopped,
		"error":        provider.StateError,
		"failed":       provider.StateError,
		"":             provider.StateUnknown,
		"weird":        provider.StateUnknown,
	}
	for in, want := range cases {
		if got := mapStatus(in); got != want {
			t.Errorf("mapStatus(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestExtractIPs_HappyPath(t *testing.T) {
	// ServerDetail.networks as the API sends it.
	body := `{
		"public": {
			"interface": "eth0", "ipv4": "203.0.113.10", "ipv6": "2001:db8::1",
			"interfaces": [{"interface": "eth0", "ipv4": "203.0.113.10", "ipv6": "2001:db8::1", "primary": true}]
		},
		"private": [{"interface": "eth1", "address": "198.51.100.5", "network": "198.51.100.0/24"}]
	}`
	var networks pidginhostsdk.ServerNetworks
	if err := json.Unmarshal([]byte(body), &networks); err != nil {
		t.Fatalf("decode networks: %v", err)
	}
	v4, v6 := extractIPs(networks)
	if v4 != "203.0.113.10" {
		t.Errorf("v4=%q", v4)
	}
	if v6 != "2001:db8::1" {
		t.Errorf("v6=%q", v6)
	}
}

func TestExtractIPs_EmptyOnUnexpectedShape(t *testing.T) {
	cases := []pidginhostsdk.ServerNetworks{
		{},
		// The API sends "" for a family the interface does not have.
		{Public: pidginhostsdk.ServerPublicNetwork{
			Interfaces: []pidginhostsdk.ServerPublicInterface{{Interface: "eth0"}},
		}},
		// A private address is never reported as the public one.
		{Private: []pidginhostsdk.ServerPrivateInterface{
			{Interface: "eth1", Address: "198.51.100.5", Network: "198.51.100.0/24"},
		}},
	}
	for _, n := range cases {
		v4, v6 := extractIPs(n)
		if v4 != "" || v6 != "" {
			t.Errorf("expected empty, got v4=%q v6=%q for %+v", v4, v6, n)
		}
	}
}

func TestExtractIPs_FallsBackToPrimaryInterface(t *testing.T) {
	// No top-level public pair: take each family from the primary
	// interface first, so a real address is not stranded.
	networks := pidginhostsdk.ServerNetworks{
		Public: pidginhostsdk.ServerPublicNetwork{
			Interfaces: []pidginhostsdk.ServerPublicInterface{
				{Interface: "eth1", Ipv4: "192.0.2.9", Ipv6: "2001:db8::9"},
				{Interface: "eth0", Ipv4: "192.0.2.5", Primary: true},
			},
		},
	}
	v4, v6 := extractIPs(networks)
	if v4 != "192.0.2.5" {
		t.Errorf("v4=%q, want 192.0.2.5 (primary interface)", v4)
	}
	if v6 != "2001:db8::9" {
		t.Errorf("v6=%q, want 2001:db8::9 (only interface with IPv6)", v6)
	}
}

func TestServerAddRequest_PassesCloudInitAsUserData(t *testing.T) {
	a := &Adapter{}
	script := "#!/bin/sh\necho bootstrap\n"
	add := a.serverAddRequest(provider.CreateRequest{Image: "debian-13", Size: "cloudv-1", CloudInit: script})
	if add.UserData == nil || *add.UserData != script {
		t.Fatalf("UserData=%v, want the CloudInit script", add.UserData)
	}
}

func TestServerAddRequest_OmitsEmptyCloudInit(t *testing.T) {
	a := &Adapter{}
	add := a.serverAddRequest(provider.CreateRequest{Image: "debian-13", Size: "cloudv-1"})
	if add.UserData != nil {
		t.Fatalf("UserData=%q, want unset when CloudInit is empty", *add.UserData)
	}
	body, err := json.Marshal(add)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), "user_data") {
		t.Errorf("request body sends user_data without CloudInit: %s", body)
	}
}

func TestServerAddRequest_MapsFieldsAndDefaults(t *testing.T) {
	a := &Adapter{cfg: adapterConfig{DefaultProject: "main", DefaultGeneration: "gen2"}}
	add := a.serverAddRequest(provider.CreateRequest{
		Hostname: "node1.example.com",
		Image:    "debian-13",
		Size:     "cloudv-1",
		SSHKeyID: "ops-key",
		Extras:   map[string]string{"fw_rules_set": "web", "generation": "gen3"},
	})
	if add.Image != "debian-13" || add.Package != "cloudv-1" {
		t.Errorf("image/package = %q/%q", add.Image, add.Package)
	}
	for name, got := range map[string]*string{
		"hostname=node1.example.com": add.Hostname,
		"ssh_pub_key_id=ops-key":     add.SshPubKeyId,
		"project=main":               add.Project,
		"fw_rules_set=web":           add.FwRulesSet,
		"generation=gen3":            add.Generation,
	} {
		want := name[strings.Index(name, "=")+1:]
		if got == nil || *got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestEncodeCredentials_RoundTrip(t *testing.T) {
	body, err := EncodeCredentials("token-abc", "https://example.com")
	if err != nil {
		t.Fatalf("EncodeCredentials: %v", err)
	}
	var out credentials
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.APIToken != "token-abc" || out.BaseURL != "https://example.com" {
		t.Errorf("round trip mismatch: %+v", out)
	}
}

// mustKeyring wraps a hex key in a decryption-only-fallback-free keyring
// for tests that previously passed the raw key string to Builder.
func mustKeyring(hexKey string) *crypto.Keyring {
	kr, err := crypto.NewKeyring(hexKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

func TestBuilder_RejectsWrongType(t *testing.T) {
	p := &models.Provider{Type: "digitalocean"}
	// Type is checked before the keyring is touched, so nil is fine here.
	if _, err := Builder(p, nil); err == nil {
		t.Fatal("expected error on type mismatch")
	}
}

func TestBuilder_RejectsMissingToken(t *testing.T) {
	const encKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	plain, _ := EncodeCredentials("", "")
	enc, err := crypto.Encrypt(plain, encKey)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	p := &models.Provider{Type: Type, CredentialsEnc: enc}
	if _, err := Builder(p, mustKeyring(encKey)); err == nil {
		t.Fatal("expected error on missing api_token")
	}
}

func TestBuilder_RejectsBadEncKey(t *testing.T) {
	const (
		realKey  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		wrongKey = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	)
	plain, _ := EncodeCredentials("ok", "")
	enc, _ := crypto.Encrypt(plain, realKey)
	p := &models.Provider{Type: Type, CredentialsEnc: enc}
	if _, err := Builder(p, mustKeyring(wrongKey)); err == nil {
		t.Fatal("expected decrypt error with wrong key")
	}
}

// TestBuilder_HappyPath exercises the full decrypt + parse path.
// Doesn't validate against the real API (which would need an
// internet round-trip and a live token); the deeper smoke test
// belongs in an integration suite gated on PIDGINHOST_API_TOKEN.
func TestBuilder_HappyPath(t *testing.T) {
	const encKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	plain, _ := EncodeCredentials("real-token", "https://www.pidginhost.com")
	enc, err := crypto.Encrypt(plain, encKey)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	p := &models.Provider{
		Type:           Type,
		CredentialsEnc: enc,
		Config:         json.RawMessage(`{"default_project":"main"}`),
	}
	a, err := Builder(p, mustKeyring(encKey))
	if err != nil {
		t.Fatalf("Builder: %v", err)
	}
	adapter, ok := a.(*Adapter)
	if !ok {
		t.Fatalf("Builder returned %T, want *Adapter", a)
	}
	if adapter.cfg.DefaultProject != "main" {
		t.Errorf("DefaultProject=%q, want main", adapter.cfg.DefaultProject)
	}
	caps := adapter.Capabilities()
	if !caps.SetRDNS {
		t.Error("expected Capabilities.SetRDNS=true")
	}
}
