package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakePushStore struct {
	mu        sync.Mutex
	upserts   []pushsub.Record
	deletes   []pushDeleteCall
	upsertErr error
	deleteErr error
}

type pushDeleteCall struct {
	AccountID uuid.UUID
	Endpoint  string
}

func (s *fakePushStore) Upsert(_ context.Context, rec pushsub.Record) (pushsub.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upsertErr != nil {
		return pushsub.Record{}, s.upsertErr
	}
	if rec.ID == uuid.Nil {
		rec.ID = uuid.New()
	}
	s.upserts = append(s.upserts, rec)
	return rec, nil
}

func (s *fakePushStore) Delete(_ context.Context, accountID uuid.UUID, endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.deletes = append(s.deletes, pushDeleteCall{AccountID: accountID, Endpoint: endpoint})
	return nil
}

func newPushSession(t *testing.T) (context.Context, domainsession.Session) {
	t.Helper()
	sess := domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
	}
	return contextWithSession(t, sess), sess
}

func validP256DH(t *testing.T) string {
	t.Helper()
	b := make([]byte, pushP256DHLen)
	b[0] = 0x04
	for i := 1; i < pushP256DHLen; i++ {
		b[i] = byte(i)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func validAuth(t *testing.T) string {
	t.Helper()
	b := make([]byte, pushAuthLen)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func mustMarshalUpsert(t *testing.T, in PushSubscriptionUpsertIn) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal upsert: %v", err)
	}
	return raw
}

func TestPushSubscriptionUpsert_HappyPath(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "key-1" }))
	ctx, sess := newPushSession(t)
	in := PushSubscriptionUpsertIn{
		Endpoint:  "https://fcm.googleapis.com/fcm/send/xxxx",
		P256DH:    validP256DH(t),
		Auth:      validAuth(t),
		UserAgent: "Mozilla/5.0 test",
	}
	out, err := h(ctx, mustMarshalUpsert(t, in))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	resp, ok := out.(PushSubscriptionUpsertOut)
	if !ok {
		t.Fatalf("unexpected out type %T", out)
	}
	if resp.KeyID != "key-1" {
		t.Fatalf("key id: %q", resp.KeyID)
	}
	if len(store.upserts) != 1 {
		t.Fatalf("store calls: %d", len(store.upserts))
	}
	got := store.upserts[0]
	if got.EmailAccountID != sess.EmailAccountID {
		t.Fatalf("account id: got %s, want %s", got.EmailAccountID, sess.EmailAccountID)
	}
	if got.Endpoint != in.Endpoint {
		t.Fatalf("endpoint: got %s, want %s", got.Endpoint, in.Endpoint)
	}
	if len(got.P256DH) != pushP256DHLen || got.P256DH[0] != 0x04 {
		t.Fatalf("p256dh not preserved")
	}
	if len(got.Auth) != pushAuthLen {
		t.Fatalf("auth length: %d", len(got.Auth))
	}
	if got.KeyID != "key-1" {
		t.Fatalf("key id not stamped: %q", got.KeyID)
	}
}

func TestPushSubscriptionUpsert_RefusesPastAccountCap(t *testing.T) {
	store := &fakePushStore{upsertErr: fmt.Errorf("upsert: %w", pushsub.ErrTooManySubscriptions)}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "key-1" }))
	ctx, _ := newPushSession(t)
	_, err := h(ctx, mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://fcm.googleapis.com/fcm/send/xxxx",
		P256DH:   validP256DH(t),
		Auth:     validAuth(t),
	}))
	var p *wmhttp.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected a problem, got %v", err)
	}
	if p.Status != 409 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 409 invalidArguments, got status=%d type=%s", p.Status, p.Type)
	}
	if !strings.Contains(p.Title, "too many push subscriptions") {
		t.Fatalf("title should name the cap, got %q", p.Title)
	}
}

func TestPushSubscriptionUpsert_TruncatesUserAgentAtUTF8Boundary(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "key-1" }))
	ctx, _ := newPushSession(t)
	ua := strings.Repeat("a", pushUserAgentMax-1) + "€"
	in := PushSubscriptionUpsertIn{
		Endpoint:  "https://fcm.googleapis.com/fcm/send/xxxx",
		P256DH:    validP256DH(t),
		Auth:      validAuth(t),
		UserAgent: ua,
	}
	if _, err := h(ctx, mustMarshalUpsert(t, in)); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if len(store.upserts) != 1 {
		t.Fatalf("store calls: %d", len(store.upserts))
	}
	got := store.upserts[0].UserAgent
	if len(got) > pushUserAgentMax {
		t.Fatalf("user agent length: got %d, max %d", len(got), pushUserAgentMax)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("user agent was truncated to invalid UTF-8: %q", got)
	}
	if got != strings.Repeat("a", pushUserAgentMax-1) {
		t.Fatalf("user agent truncation: got %q", got)
	}
}

func TestValidatePushEndpoint_AcceptsBrowserEndpointShapes(t *testing.T) {
	cases := map[string]string{
		"fcm":              "https://fcm.googleapis.com/fcm/send/eRxPXsi-1ug:APA91bExample",
		"mozilla autopush": "https://updates.push.services.mozilla.com/wpush/v2/0123456789abcdef",
		"apple webpush":    "https://webpush.push.apple.com/3/device/abcdef0123456789",
		"apple wildcard":   "https://web.push.apple.com/QHabcdef0123456789",
		"explicit 443":     "https://fcm.googleapis.com:443/fcm/send/with-port",
	}
	for name, endpoint := range cases {
		if err := validatePushEndpoint(endpoint); err != nil {
			t.Fatalf("%s: expected endpoint to pass, got %v", name, err)
		}
	}
}

func TestPushSubscriptionUpsert_RejectsBadEndpoint(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "k" }))
	ctx, _ := newPushSession(t)
	cases := map[string]string{
		"http":                     "http://example.com/push",
		"missing":                  "",
		"loopback ip":              "https://127.0.0.1/push",
		"private ip":               "https://10.0.0.5/push",
		"link-local":               "https://169.254.1.1/push",
		"reserved documentation":   "https://192.0.2.20/push",
		"cgnat":                    "https://100.64.0.5/push",
		"ipv6 loopback":            "https://[::1]/push",
		"ipv6 link-local zone":     "https://[fe80::1%25en0]/push",
		"ipv6 documentation":       "https://[2001:db8::1]/push",
		"ipv6 site-local":          "https://[fec0::1]/push",
		"ipv6 site-local upper":    "https://[feff:ffff::1]/push",
		"ipv6 compatible loopback": "https://[::127.0.0.1]/push",
		"nat64 loopback":           "https://[64:ff9b::7f00:1]/push",
		"6to4 loopback":            "https://[2002:7f00:1::]/push",
		"localhost":                "https://localhost/push",
		"single-label host":        "https://push/push",
		"local suffix":             "https://router.local/push",
		"percent-encoded host":     "https://%6cocalhost/push",
		"percent-encoded loopback": "https://%31%32%37.0.0.1/push",
		"userinfo":                 "https://user:pass@push.example.com/x",
		"fragment":                 "https://push.example.com/x#frag",
		"non-default port":         "https://push.example.com:8443/x",
		"invalid port":             "https://push.example.com:bad/x",
		"numeric quad":             "https://127.000.000.001/push",
	}
	for name, endpoint := range cases {
		in := PushSubscriptionUpsertIn{
			Endpoint: endpoint,
			P256DH:   validP256DH(t),
			Auth:     validAuth(t),
		}
		_, err := h(ctx, mustMarshalUpsert(t, in))
		var p *wmhttp.Problem
		if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
			t.Fatalf("%s: expected 400 invalid-args, got %v", name, err)
		}
	}
	if len(store.upserts) != 0 {
		t.Fatalf("store should never see bad inputs: %d calls", len(store.upserts))
	}
}

func TestPushSubscriptionUpsert_RejectsBadKeys(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "k" }))
	ctx, _ := newPushSession(t)

	// Wrong length p256dh.
	shortP := base64.RawURLEncoding.EncodeToString(make([]byte, 10))
	_, err := h(ctx, mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://push.example.com/x", P256DH: shortP, Auth: validAuth(t),
	}))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("short p256dh: %v", err)
	}

	// p256dh with wrong leading byte.
	bad := make([]byte, pushP256DHLen)
	bad[0] = 0x02
	_, err = h(ctx, mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://push.example.com/x",
		P256DH:   base64.RawURLEncoding.EncodeToString(bad),
		Auth:     validAuth(t),
	}))
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("compressed p256dh: %v", err)
	}

	// Wrong length auth.
	shortA := base64.RawURLEncoding.EncodeToString(make([]byte, 5))
	_, err = h(ctx, mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://push.example.com/x", P256DH: validP256DH(t), Auth: shortA,
	}))
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("short auth: %v", err)
	}
}

func TestDecodePushKey_RejectsPaddedWrongLength(t *testing.T) {
	_, err := decodePushKey("aaa=", pushAuthLen, "auth")
	var fieldErr *pushFieldError
	if !errors.As(err, &fieldErr) {
		t.Fatalf("expected pushFieldError for padded short key, got %T %v", err, err)
	}
	if fieldErr.want != pushAuthLen || fieldErr.got != 2 {
		t.Fatalf("wrong length detail: want=%d got=%d", fieldErr.want, fieldErr.got)
	}
}

func TestPushSubscriptionUpsert_NoVAPIDReturns503(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "" }))
	ctx, _ := newPushSession(t)
	_, err := h(ctx, mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://push.example.com/x",
		P256DH:   validP256DH(t),
		Auth:     validAuth(t),
	}))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 503 {
		t.Fatalf("expected 503 when VAPID missing, got %v", err)
	}
}

func TestPushSubscriptionUpsert_RequiresSession(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionUpsert(store, VAPIDKeyIDFunc(func() string { return "k" }))
	_, err := h(context.Background(), mustMarshalUpsert(t, PushSubscriptionUpsertIn{
		Endpoint: "https://push.example.com/x",
		P256DH:   validP256DH(t),
		Auth:     validAuth(t),
	}))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 {
		t.Fatalf("expected 401 without session, got %v", err)
	}
}

func TestPushSubscriptionDelete_HappyPath(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionDelete(store)
	ctx, sess := newPushSession(t)
	in := PushSubscriptionDeleteIn{Endpoint: "https://push.example.com/x"}
	raw, _ := json.Marshal(in)
	if _, err := h(ctx, raw); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(store.deletes) != 1 {
		t.Fatalf("store calls: %d", len(store.deletes))
	}
	if store.deletes[0].AccountID != sess.EmailAccountID {
		t.Fatalf("wrong account scope: got %s", store.deletes[0].AccountID)
	}
	if store.deletes[0].Endpoint != in.Endpoint {
		t.Fatalf("endpoint not forwarded")
	}
}

func TestPushSubscriptionDelete_RejectsBadEndpoint(t *testing.T) {
	store := &fakePushStore{}
	h := PushSubscriptionDelete(store)
	ctx, _ := newPushSession(t)
	raw, _ := json.Marshal(PushSubscriptionDeleteIn{Endpoint: "ftp://x"})
	_, err := h(ctx, raw)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("bad endpoint: %v", err)
	}
	if len(store.deletes) != 0 {
		t.Fatalf("store should not be called on bad input")
	}
}
