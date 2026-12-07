// WebPush sender for Phase 3. Wraps SherClockHolmes/webpush-go to
// keep RFC 8291 (aes128gcm payload encryption) + RFC 8292 (VAPID JWT
// signing) implementations off our maintenance burden while we own
// the policy bits: how long a payload lives, how we classify push
// service responses, and how the surrounding fan-out reacts.

package push

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
)

// DefaultPushTTL is the per-message lifetime we hand to the push
// service. Mailbox-change notifications stay relevant for roughly the
// length of an interactive session; beyond that the SPA polls on next
// open. 4 hours matches what FCM/Mozilla examples use as a typical
// short-lived notification TTL.
const DefaultPushTTL = 4 * time.Hour

// SendOutcome categorises a push attempt so the fan-out can act on it
// without re-reading the underlying HTTP status. The three buckets are
// terminal-success, terminal-failure (subscription gone), and
// transient (retry later).
type SendOutcome int

const (
	// OutcomeUnknown is the zero value; treat as transient.
	OutcomeUnknown SendOutcome = iota
	// OutcomeDelivered means the push service accepted the payload
	// (HTTP 201 / 200). The subscription stays live; the caller bumps
	// last_seen.
	OutcomeDelivered
	// OutcomeExpired means the subscription is permanently gone (404
	// / 410). The caller MarkFailed-s the row so the fan-out skips it
	// on the next round.
	OutcomeExpired
	// OutcomeTransient means the push service rejected the payload
	// temporarily (401 / 429 / 5xx). The caller retries after
	// RetryAfter (if set) or backs off.
	OutcomeTransient
	// OutcomePayloadTooLarge means the payload exceeded the
	// service-advertised maximum (413). The caller MUST shrink the
	// payload before retry; resending the same body would loop.
	OutcomePayloadTooLarge
	// OutcomeRejected means the push service refused the payload for
	// a non-recoverable reason that does not invalidate the
	// subscription (400 / 403 -- typically VAPID misconfig). Treat as
	// fatal for the message but keep the subscription.
	OutcomeRejected
)

// SendResult is the per-attempt verdict the fan-out persists.
type SendResult struct {
	Outcome    SendOutcome
	StatusCode int
	// RetryAfter is parsed from the Retry-After header on transient
	// responses; zero means the push service did not signal a delay.
	RetryAfter time.Duration
}

// SenderConfig collects the knobs the production sender needs at
// construction time. PushTTL defaults to DefaultPushTTL when zero;
// HTTPClient defaults to the public-only endpoint client (see
// newEndpointClient) when nil. Tests inject their own.
type SenderConfig struct {
	VAPID      VAPIDConfig
	PushTTL    time.Duration
	HTTPClient *http.Client
}

// Sender owns a single VAPID config plus an *http.Client and exposes a
// narrow Send method the fan-out calls per subscription.
type Sender struct {
	vapid      VAPIDConfig
	ttl        time.Duration
	httpClient *http.Client
}

// NewSender returns a Sender bound to cfg. Returns ErrVAPIDNotConfigured
// when the VAPID half is empty -- the fan-out caller checks this and
// short-circuits the rest of the push pipeline.
func NewSender(cfg SenderConfig) (*Sender, error) {
	if err := cfg.VAPID.Validate(); err != nil {
		return nil, err
	}
	ttl := cfg.PushTTL
	if ttl <= 0 {
		ttl = DefaultPushTTL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = newEndpointClient(endpointClientConfig{checkDial: checkPublicDial})
	}
	return &Sender{
		vapid:      cfg.VAPID,
		ttl:        ttl,
		httpClient: client,
	}, nil
}

// Send delivers payload to the WebPush endpoint sub describes. The
// caller owns retry policy; Send itself attempts exactly one POST.
// Payload is treated as read-only so callers may reuse a slice across
// concurrent sends. Returns SendResult with Outcome classifying the
// response.
func (s *Sender) Send(ctx context.Context, sub pushsub.Record, payload []byte) (SendResult, error) {
	if s == nil {
		return SendResult{}, errors.New("push: sender is nil")
	}
	if sub.Endpoint == "" {
		return SendResult{}, errors.New("push: subscription has no endpoint")
	}
	if len(sub.P256DH) != 65 || len(sub.Auth) != 16 {
		return SendResult{}, errors.New("push: subscription key material is malformed")
	}

	webpushSub := &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: base64URLEncode(sub.P256DH),
			Auth:   base64URLEncode(sub.Auth),
		},
	}
	opts := &webpush.Options{
		HTTPClient:      s.httpClient,
		Subscriber:      webpushSubscriber(s.vapid.Subject),
		VAPIDPublicKey:  s.vapid.PublicKey,
		VAPIDPrivateKey: s.vapid.PrivateKey,
		TTL:             int(s.ttl / time.Second),
		Topic:           "", // mailbox-changed events do not coalesce
		Urgency:         webpush.UrgencyNormal,
	}
	// webpush-go appends padding to the supplied slice, which can
	// write into caller-owned capacity. Keep Sender's API read-only.
	payloadForSend := append([]byte(nil), payload...)
	resp, err := webpush.SendNotificationWithContext(ctx, payloadForSend, webpushSub, opts)
	if err != nil {
		closeResponseBody(resp)
		return SendResult{}, err
	}
	defer closeResponseBody(resp)
	return classifyResponse(resp), nil
}

func classifyResponse(resp *http.Response) SendResult {
	res := SendResult{StatusCode: resp.StatusCode}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		res.Outcome = OutcomeDelivered
	case resp.StatusCode == http.StatusGone, resp.StatusCode == http.StatusNotFound:
		res.Outcome = OutcomeExpired
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		res.Outcome = OutcomePayloadTooLarge
	case resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode >= 500:
		res.Outcome = OutcomeTransient
		res.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	default:
		// 400 / 403 etc. The push service rejected this payload but
		// the subscription itself may still be valid; keep it so VAPID
		// rotation does not orphan rows.
		res.Outcome = OutcomeRejected
	}
	return res
}

func closeResponseBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	// Drain body so the underlying connection can be reused.
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// parseRetryAfter accepts both the integer-seconds and HTTP-date
// forms of Retry-After. Unparseable / negative values return zero so
// the caller falls back to its own backoff.
func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// base64URLEncode is the unpadded base64url encoder; the webpush
// library expects the keys in this form (which is also the on-disk
// representation the SPA originally handed to PushSubscription/upsert).
func base64URLEncode(in []byte) string {
	return base64.RawURLEncoding.EncodeToString(in)
}

// webpush-go expects a bare email and prefixes mailto: itself. The
// PH Panel config stores a standards-shaped subject URI, so normalize
// just before crossing the library boundary.
func webpushSubscriber(subject string) string {
	if len(subject) >= len("mailto:") && strings.EqualFold(subject[:len("mailto:")], "mailto:") {
		return subject[len("mailto:"):]
	}
	if len(subject) >= len("https:") && strings.EqualFold(subject[:len("https:")], "https:") {
		return "https:" + subject[len("https:"):]
	}
	return subject
}

// EncodePayload is a tiny helper used by the delivery observers in
// stage D to build a JSON push payload that matches the service
// worker's message handler contract. Putting it on the Sender keeps
// the wire shape colocated with the sender + tests.
func EncodePayload(buf *bytes.Buffer, mailboxID, accountID, kind string) {
	buf.Reset()
	buf.WriteString(`{"type":"`)
	jsonEscape(buf, kind)
	buf.WriteString(`","mailbox_id":"`)
	jsonEscape(buf, mailboxID)
	buf.WriteString(`","email_account_id":"`)
	jsonEscape(buf, accountID)
	buf.WriteString(`"}`)
}

func jsonEscape(buf *bytes.Buffer, s string) {
	for _, r := range s {
		switch r {
		case '"', '\\':
			buf.WriteByte('\\')
			buf.WriteRune(r)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				// Control byte; emit \u00XX so the SW JSON
				// parser does not choke. fmt.Fprintf bypasses
				// the rune->byte cast that gosec G115 flags.
				fmt.Fprintf(buf, `\u%04x`, r)
				continue
			}
			buf.WriteRune(r)
		}
	}
}
