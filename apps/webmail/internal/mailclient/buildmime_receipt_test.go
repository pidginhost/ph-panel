package mailclient

import (
	"strings"
	"testing"
)

func TestBuildMIMEStampsMessageID(t *testing.T) {
	raw := string(buildMIME("sender@example.test", SendOptions{
		To:        []string{"rcpt@example.test"},
		Subject:   "hi",
		Body:      "body",
		MessageID: "<abc123@example.test>",
	}))
	if !strings.Contains(raw, "Message-ID: <abc123@example.test>\r\n") {
		t.Fatalf("expected Message-ID header, got:\n%s", raw)
	}
}

func TestBuildMIMEEmitsDispositionNotificationToFrom(t *testing.T) {
	raw := string(buildMIME("sender@example.test", SendOptions{
		To:             []string{"rcpt@example.test"},
		Subject:        "hi",
		Body:           "body",
		RequestReceipt: true,
	}))
	if !strings.Contains(raw, "Disposition-Notification-To: sender@example.test\r\n") {
		t.Fatalf("expected Disposition-Notification-To set to the From address, got:\n%s", raw)
	}
}

func TestBuildMIMEEmitsDispositionNotificationToReceiptAddress(t *testing.T) {
	raw := string(buildMIME("login@example.test", SendOptions{
		To:             []string{"rcpt@example.test"},
		Subject:        "hi",
		Body:           "body",
		RequestReceipt: true,
		ReceiptTo:      "identity@example.test",
	}))
	if !strings.Contains(raw, "Disposition-Notification-To: identity@example.test\r\n") {
		t.Fatalf("expected Disposition-Notification-To set to the identity address, got:\n%s", raw)
	}
}

func TestBuildMIMEOmitsReceiptHeadersByDefault(t *testing.T) {
	raw := string(buildMIME("sender@example.test", SendOptions{
		To:      []string{"rcpt@example.test"},
		Subject: "hi",
		Body:    "body",
	}))
	if strings.Contains(raw, "Disposition-Notification-To:") {
		t.Fatalf("did not expect a receipt header by default, got:\n%s", raw)
	}
	if strings.Contains(raw, "Message-ID:") {
		t.Fatalf("did not expect a Message-ID when none was supplied, got:\n%s", raw)
	}
}
