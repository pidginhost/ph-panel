package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

func genVAPIDEnv(t *testing.T) map[string]string {
	t.Helper()
	var out bytes.Buffer
	if err := runGenVAPIDKeys(&out); err != nil {
		t.Fatalf("runGenVAPIDKeys: %v", err)
	}
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || value == "" {
			t.Fatalf("output line %q is not KEY=value", line)
		}
		env[key] = value
	}
	return env
}

// The output is pasted (or appended by install-apps.sh) into webmail.env,
// so it must be exactly the variables config.Load reads, forming a pair
// the startup validator accepts once VAPID_SUBJECT is set.
func TestRunGenVAPIDKeysPrintsAValidWebmailEnvPair(t *testing.T) {
	env := genVAPIDEnv(t)
	if len(env) != 3 {
		t.Fatalf("got keys %v, want VAPID_PRIVATE_KEY, VAPID_PUBLIC_KEY, VAPID_KEY_ID", env)
	}
	cfg := push.VAPIDConfig{
		PrivateKey: env["VAPID_PRIVATE_KEY"],
		PublicKey:  env["VAPID_PUBLIC_KEY"],
		Subject:    "mailto:postmaster@example.com",
		KeyID:      env["VAPID_KEY_ID"],
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("generated config does not validate: %v", err)
	}
}

func TestRunGenVAPIDKeysNeverRepeatsAKey(t *testing.T) {
	first, second := genVAPIDEnv(t), genVAPIDEnv(t)
	if first["VAPID_PRIVATE_KEY"] == second["VAPID_PRIVATE_KEY"] {
		t.Fatal("two runs printed the same private key")
	}
	// The key id names the key push_subscription rows were registered
	// under, so a new key must get a new id.
	if first["VAPID_KEY_ID"] == second["VAPID_KEY_ID"] {
		t.Fatal("two different keys share a key id")
	}
}
