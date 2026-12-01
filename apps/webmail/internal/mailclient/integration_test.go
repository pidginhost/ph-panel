//go:build integration

// Live IMAP/SMTP integration test. It exercises the real network path —
// IMAPS dial + login, SMTPS submit, and the fetch + MIME parse
// round-trip — against a running mail server. It is build-tagged
// (`integration`) and skips unless TEST_MAIL_HOST is set, so the default
// `go test -tags=integration ./...` CI job (which has no mail service)
// stays green. Run it against the greenmail fixture in
// docker-compose.test.yml; see docs/integration-mail.md.

package mailclient

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func mailIntegrationConfig(t *testing.T) Config {
	t.Helper()
	host := os.Getenv("TEST_MAIL_HOST")
	if host == "" {
		t.Skip("TEST_MAIL_HOST unset; skipping live mail integration test")
	}
	return Config{
		IMAPHost: host,
		IMAPPort: envOr("TEST_MAIL_IMAPS_PORT", "3993"),
		SMTPHost: host,
		// Use the fixture's implicit-TLS SMTPS listener: greenmail's plain
		// SMTP port (3025) does not implement STARTTLS, and the client never
		// sends mail unencrypted.
		SMTPPort:        envOr("TEST_MAIL_SMTPS_PORT", "3465"),
		SMTPImplicitTLS: true,
		Username:        envOr("TEST_MAIL_USER", "alice@example.test"),
		Password:        envOr("TEST_MAIL_PASS", "secret"),
		InsecureTLS:     true, // the fixture serves a self-signed cert
	}
}

func TestIntegration_DialAndListFolders(t *testing.T) {
	cfg := mailIntegrationConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	mc, err := Dial(ctx, cfg)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = mc.Close() }()

	folders, err := mc.ListFolders(ctx)
	if err != nil {
		t.Fatalf("list folders: %v", err)
	}
	hasInbox := false
	for _, f := range folders {
		if strings.EqualFold(f.Name, "INBOX") {
			hasInbox = true
		}
	}
	if !hasInbox {
		t.Fatalf("expected an INBOX folder, got %+v", folders)
	}
}

func TestIntegration_SendAndFetchRoundTrip(t *testing.T) {
	cfg := mailIntegrationConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	mc, err := Dial(ctx, cfg)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = mc.Close() }()
	if _, err := mc.ListFolders(ctx); err != nil {
		t.Fatalf("list folders: %v", err)
	}

	subject := fmt.Sprintf("wm-integration-%d-%d", os.Getpid(), time.Now().UnixNano())
	const marker = "integration body line"
	body := marker + "\r\nsecond line"

	if _, err := mc.Send(ctx, SendOptions{
		To:      []string{cfg.Username},
		Subject: subject,
		Body:    body,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}

	// Local delivery is near-instant but not synchronous; poll INBOX
	// for the message we just sent to ourselves.
	var found *Message
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && found == nil {
		uids, err := mc.SearchUIDs(ctx, "INBOX", nil)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		for i := len(uids) - 1; i >= 0; i-- {
			msg, ferr := mc.FetchMessage(ctx, "INBOX", uids[i], false)
			if ferr != nil {
				continue
			}
			if msg.Subject == subject {
				found = msg
				break
			}
		}
		if found == nil {
			time.Sleep(500 * time.Millisecond)
		}
	}

	if found == nil {
		t.Fatal("sent message never arrived in INBOX")
	}
	if !strings.Contains(found.Body, marker) {
		t.Fatalf("body did not round-trip through the parser: %q", found.Body)
	}
}
