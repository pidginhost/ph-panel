package service

import "testing"

func TestDefaultAgentURL(t *testing.T) {
	tests := []struct {
		address string
		want    string
	}{
		{"192.0.2.10", "https://192.0.2.10:9090"},
		{"2001:db8::1", "https://[2001:db8::1]:9090"},
		{"[2001:db8::1]", "https://[2001:db8::1]:9090"},
		{" node.example.net ", "https://node.example.net:9090"},
		{"", ""},
	}

	for _, tc := range tests {
		t.Run(tc.address, func(t *testing.T) {
			if got := DefaultAgentURL(tc.address); got != tc.want {
				t.Fatalf("DefaultAgentURL(%q) = %q, want %q", tc.address, got, tc.want)
			}
		})
	}
}
