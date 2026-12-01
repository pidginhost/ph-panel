package mailaddr

import "testing"

func TestParseMailboxRejectsAddressGroups(t *testing.T) {
	for _, raw := range []string{
		"List: alice@example.com, bob@example.com;",
		"List: alice@example.com;",
	} {
		if addr, err := ParseMailbox(raw); err == nil {
			t.Fatalf("ParseMailbox(%q)=%+v, want error", raw, addr)
		}
	}
}

func TestParseMailboxAllowsMailboxDisplayForms(t *testing.T) {
	cases := []struct {
		raw     string
		name    string
		address string
	}{
		{raw: "alice@example.com", address: "alice@example.com"},
		{raw: "Alice Example <alice@example.com>", name: "Alice Example", address: "alice@example.com"},
		{raw: "\"List: Alice\" <alice@example.com>", name: "List: Alice", address: "alice@example.com"},
	}

	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			addr, err := ParseMailbox(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if addr.Name != tc.name || addr.Address != tc.address {
				t.Fatalf("ParseMailbox(%q)=%+v", tc.raw, addr)
			}
		})
	}
}
