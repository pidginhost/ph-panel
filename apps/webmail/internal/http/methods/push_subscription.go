// PushSubscription/upsert + PushSubscription/delete — Phase 3 RPC
// surface the webmail SPA's service worker calls after
// PushManager.subscribe to register a browser endpoint with the
// server. The fan-out path in internal/push reads the resulting rows
// when an IDLE event arrives and no SSE consumer is bound to the
// affected mailbox.
//
// SSRF posture: the endpoint URL is opaque to us but we never want
// the eventual fan-out to POST to a private network or localhost. The
// upsert handler rejects what it can see up front (scheme, port,
// address literals, private-use names) so the tenant gets a clear
// error; the delivery client enforces the address policy at dial time.

package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// PushSubscriptionStore is the narrow seam the RPCs consume; production
// wires *pushsub.Repo.
type PushSubscriptionStore interface {
	Upsert(ctx context.Context, in pushsub.Record) (pushsub.Record, error)
	Delete(ctx context.Context, accountID uuid.UUID, endpoint string) error
}

// VAPIDKeyIDProvider returns the active VAPID key id the server uses to
// sign push messages. The upsert handler stamps it onto every new row
// so a later key rotation can be detected at fan-out time without
// re-prompting the user for notification permission. Empty means the
// deployment has no VAPID config; the handler refuses subscribe in
// that case.
type VAPIDKeyIDProvider interface {
	VAPIDKeyID() string
}

// VAPIDKeyIDFunc adapts a plain string getter to VAPIDKeyIDProvider.
type VAPIDKeyIDFunc func() string

// VAPIDKeyID implements VAPIDKeyIDProvider.
func (f VAPIDKeyIDFunc) VAPIDKeyID() string {
	if f == nil {
		return ""
	}
	return f()
}

// PushSubscriptionUpsertIn carries the PushSubscription fields the SPA
// pulls from the browser's PushManager.subscribe() result.
type PushSubscriptionUpsertIn struct {
	Endpoint  string `json:"endpoint"`
	P256DH    string `json:"p256dh"` // base64url, 65 raw bytes (uncompressed P-256)
	Auth      string `json:"auth"`   // base64url, 16 raw bytes
	UserAgent string `json:"user_agent"`
}

// PushSubscriptionUpsertOut acknowledges the server-side row and echoes
// the key id the SPA may compare against /api/push/public-key for
// rotation detection.
type PushSubscriptionUpsertOut struct {
	ID    uuid.UUID `json:"id"`
	KeyID string    `json:"key_id"`
}

// PushSubscriptionDeleteIn carries the endpoint to remove. The SPA
// must send the same endpoint string the browser handed it; the server
// only deletes within the active session's account scope.
type PushSubscriptionDeleteIn struct {
	Endpoint string `json:"endpoint"`
}

// PushSubscriptionDeleteOut is empty -- a successful unsubscribe
// returns 200 with no body fields.
type PushSubscriptionDeleteOut struct{}

const (
	pushP256DHLen      = 65 // uncompressed P-256 point: 0x04 || X(32) || Y(32)
	pushAuthLen        = 16 // RFC 8291 auth secret
	pushEndpointMaxLen = 2048
	pushUserAgentMax   = 512
)

// PushSubscriptionUpsert returns the PushSubscription/upsert handler.
func PushSubscriptionUpsert(store PushSubscriptionStore, keys VAPIDKeyIDProvider) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if store == nil {
			return nil, internalProblem("PushSubscription/upsert is not wired")
		}
		if keys == nil {
			return nil, internalProblem("PushSubscription/upsert is not wired")
		}
		keyID := strings.TrimSpace(keys.VAPIDKeyID())
		if keyID == "" {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInternal,
				Title:  "push subscriptions are disabled on this deployment",
				Status: 503,
			}
		}
		var in PushSubscriptionUpsertIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed PushSubscription/upsert arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		endpoint := strings.TrimSpace(in.Endpoint)
		if err := validatePushEndpoint(endpoint); err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "PushSubscription/upsert requires a valid endpoint",
				Status: 400,
				Detail: err.Error(),
			}
		}
		p256, err := decodePushKey(in.P256DH, pushP256DHLen, "p256dh")
		if err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "PushSubscription/upsert requires a valid p256dh",
				Status: 400,
				Detail: err.Error(),
			}
		}
		if p256[0] != 0x04 {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "PushSubscription/upsert requires an uncompressed p256dh",
				Status: 400,
				Detail: "p256dh must start with the 0x04 uncompressed tag",
			}
		}
		auth, err := decodePushKey(in.Auth, pushAuthLen, "auth")
		if err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "PushSubscription/upsert requires a valid auth secret",
				Status: 400,
				Detail: err.Error(),
			}
		}
		ua := strings.TrimSpace(in.UserAgent)
		if len(ua) > pushUserAgentMax {
			ua = truncateUTF8Bytes(ua, pushUserAgentMax)
		}
		rec, err := store.Upsert(ctx, pushsub.Record{
			EmailAccountID: s.EmailAccountID,
			Endpoint:       endpoint,
			P256DH:         p256,
			Auth:           auth,
			KeyID:          keyID,
			UserAgent:      ua,
		})
		if errors.Is(err, pushsub.ErrTooManySubscriptions) {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "too many push subscriptions for this account",
				Status: 409,
				Detail: "turn off notifications in another browser or device first",
			}
		}
		if err != nil {
			return nil, internalProblem("PushSubscription/upsert: store error")
		}
		return PushSubscriptionUpsertOut{ID: rec.ID, KeyID: rec.KeyID}, nil
	}
}

// PushSubscriptionDelete returns the PushSubscription/delete handler.
func PushSubscriptionDelete(store PushSubscriptionStore) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if store == nil {
			return nil, internalProblem("PushSubscription/delete is not wired")
		}
		var in PushSubscriptionDeleteIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed PushSubscription/delete arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		endpoint := strings.TrimSpace(in.Endpoint)
		if err := validatePushEndpoint(endpoint); err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "PushSubscription/delete requires a valid endpoint",
				Status: 400,
				Detail: err.Error(),
			}
		}
		if err := store.Delete(ctx, s.EmailAccountID, endpoint); err != nil {
			return nil, internalProblem("PushSubscription/delete: store error")
		}
		return PushSubscriptionDeleteOut{}, nil
	}
}

func decodePushKey(encoded string, want int, label string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, errPushFieldMissing(label)
	}
	// Browsers emit base64url without padding; accept the padded
	// variant too because some libraries normalize before sending.
	decoders := []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding}
	var last error
	for _, dec := range decoders {
		b, err := dec.DecodeString(encoded)
		if err == nil {
			if len(b) != want {
				return nil, errPushFieldLength(label, want, len(b))
			}
			return b, nil
		}
		last = err
	}
	return nil, last
}

func errPushFieldMissing(label string) error {
	return &pushFieldError{label: label, msg: "missing"}
}

func errPushFieldLength(label string, want, got int) error {
	return &pushFieldError{label: label, msg: "wrong length", want: want, got: got}
}

type pushFieldError struct {
	label string
	msg   string
	want  int
	got   int
}

func (e *pushFieldError) Error() string {
	if e.want > 0 {
		return e.label + ": " + e.msg + " (want " + strconv.Itoa(e.want) + " bytes, got " + strconv.Itoa(e.got) + ")"
	}
	return e.label + ": " + e.msg
}

// validatePushEndpoint rejects URLs that would cause the WebPush fan-out
// to leak credentials to a private network. The browser only ever
// produces https:// URLs pointing at the platform push service; anything
// else is either misconfigured or actively malicious.
func validatePushEndpoint(raw string) error {
	if raw == "" {
		return errPushEndpoint("endpoint is required")
	}
	if len(raw) > pushEndpointMaxLen {
		return errPushEndpoint("endpoint too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errPushEndpoint("endpoint is not a URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errPushEndpoint("endpoint must use https")
	}
	if u.User != nil {
		return errPushEndpoint("endpoint must not include userinfo")
	}
	if u.Fragment != "" {
		return errPushEndpoint("endpoint must not include fragment")
	}
	host := u.Hostname()
	if host == "" {
		return errPushEndpoint("endpoint has no host")
	}
	if port := u.Port(); port != "" && port != "443" {
		return errPushEndpoint("endpoint must use the default https port")
	}
	if u.Port() == "" && endpointHostHasPortDelimiter(u.Host) {
		return errPushEndpoint("endpoint port is invalid")
	}
	if strings.Contains(u.Host, "%") || strings.Contains(host, "%") {
		return errPushEndpoint("endpoint host must not use escapes")
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return errPushEndpoint("endpoint has no host")
	}
	// Reject any IP literal that would target a private/loopback/
	// link-local range. DNS is not resolved here: a name can change
	// its answer after registration, so the push delivery client
	// re-applies the same address policy to every address it
	// connects to.
	if addr, ok := parseEndpointAddr(host); ok {
		if !push.IsPublicAddr(addr) {
			return errPushEndpoint("endpoint targets a non-public IP")
		}
	} else if looksLikeIPv4Literal(host) {
		return errPushEndpoint("endpoint host is invalid")
	} else if !isValidDNSHost(host) {
		return errPushEndpoint("endpoint host is invalid")
	} else if isUnsafeHost(host) {
		return errPushEndpoint("endpoint targets a non-public host")
	}
	return nil
}

func parseEndpointAddr(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isUnsafeHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" || !strings.Contains(h, ".") {
		return true
	}
	// .localhost / .local / .internal are reserved for private use
	// per RFC 6761 / mDNS conventions.
	for _, suffix := range []string{".localhost", ".local", ".internal", ".intranet", ".private"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func looksLikeIPv4Literal(host string) bool {
	parts := strings.Split(host, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func isValidDNSHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func endpointHostHasPortDelimiter(host string) bool {
	if strings.HasPrefix(host, "[") {
		end := strings.LastIndex(host, "]")
		return end >= 0 && len(host) > end+1 && host[end+1] == ':'
	}
	return strings.Contains(host, ":")
}

func truncateUTF8Bytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

type pushEndpointError struct{ msg string }

func errPushEndpoint(msg string) error { return &pushEndpointError{msg: msg} }
func (e *pushEndpointError) Error() string {
	return e.msg
}
