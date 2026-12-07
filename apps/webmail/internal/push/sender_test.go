package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
)

// pushTestServer mocks a WebPush service. The test harness controls
// status code and Retry-After header per request.
func pushTestServer(t *testing.T, status int, retryAfter string) (*pushTestService, *atomicCount) {
	t.Helper()
	calls := &atomicCount{}
	srv := newPushTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Sanity-check what the webpush library packs into the request
		// so a future library change does not silently break framing.
		if r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Errorf("Content-Encoding=%q, want aes128gcm", r.Header.Get("Content-Encoding"))
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("Content-Type=%q, want application/octet-stream", r.Header.Get("Content-Type"))
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") {
			t.Errorf("Authorization=%q, want vapid prefix", r.Header.Get("Authorization"))
		}
		if r.Header.Get("TTL") == "" {
			t.Errorf("missing TTL header")
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
	}))
	return srv, calls
}

type pushTestService struct {
	URL    string
	client *http.Client
}

func newPushTestService(t *testing.T, handler http.Handler) *pushTestService {
	t.Helper()
	return &pushTestService{
		URL:    "http://push.test",
		client: pushTestClient(handler),
	}
}

type pushRoundTripFunc func(*http.Request) (*http.Response, error)

func (f pushRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func pushTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}

type atomicCount struct {
	v atomic.Int64
}

func (c *atomicCount) Add(n int) { c.v.Add(int64(n)) }
func (c *atomicCount) Load() int { return int(c.v.Load()) }

func newSenderForTest(t *testing.T, clients ...*http.Client) *Sender {
	t.Helper()
	priv, pub, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("vapid keys: %v", err)
	}
	var client *http.Client
	if len(clients) > 0 {
		client = clients[0]
	}
	s, err := NewSender(SenderConfig{
		VAPID: VAPIDConfig{
			PrivateKey: priv,
			PublicKey:  pub,
			Subject:    "mailto:webmaster@example.com",
			KeyID:      "test-key-1",
		},
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("new sender: %v", err)
	}
	return s
}

func newSubscription(t *testing.T, endpoint string) pushsub.Record {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ecdh keygen: %v", err)
	}
	pub := priv.PublicKey().Bytes()
	if len(pub) != 65 {
		t.Fatalf("unexpected public key length: %d", len(pub))
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatalf("rand auth: %v", err)
	}
	return pushsub.Record{
		ID:       uuid.New(),
		Endpoint: endpoint,
		P256DH:   pub,
		Auth:     auth,
		KeyID:    "test-key-1",
	}
}

func TestSender_Send_DeliveredOn201(t *testing.T) {
	srv, calls := pushTestServer(t, http.StatusCreated, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/abc"), []byte(`{"x":1}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
	if res.Outcome != OutcomeDelivered || res.StatusCode != 201 {
		t.Fatalf("res=%+v", res)
	}
}

func TestSender_Send_DoesNotMutatePayloadBackingArray(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusCreated, "")
	s := newSenderForTest(t, srv.client)
	message := []byte(`{"x":1}`)
	backing := bytes.Repeat([]byte{0xa5}, 8192)
	copy(backing, message)
	payload := backing[:len(message)]
	want := append([]byte(nil), backing...)

	if _, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/immutable"), payload); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !bytes.Equal(backing, want) {
		t.Fatal("Send mutated the caller-owned payload backing array")
	}
}

func TestSender_Send_ExpiredOn410(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusGone, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/gone"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeExpired {
		t.Fatalf("outcome=%v", res.Outcome)
	}
}

func TestSender_Send_ExpiredOn404(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusNotFound, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/gone"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeExpired {
		t.Fatalf("outcome=%v", res.Outcome)
	}
}

func TestSender_Send_TransientWithRetryAfterSeconds(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusTooManyRequests, "30")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/throttle"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeTransient {
		t.Fatalf("outcome=%v", res.Outcome)
	}
	if res.RetryAfter != 30*time.Second {
		t.Fatalf("retry after=%v, want 30s", res.RetryAfter)
	}
}

func TestSender_Send_TransientOn401(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusUnauthorized, "15")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/auth"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeTransient {
		t.Fatalf("outcome=%v", res.Outcome)
	}
	if res.RetryAfter != 15*time.Second {
		t.Fatalf("retry after=%v, want 15s", res.RetryAfter)
	}
}

func TestSender_Send_TransientOn5xx(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusServiceUnavailable, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/down"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeTransient {
		t.Fatalf("outcome=%v", res.Outcome)
	}
}

func TestSender_Send_PayloadTooLargeOn413(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusRequestEntityTooLarge, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/big"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomePayloadTooLarge {
		t.Fatalf("outcome=%v", res.Outcome)
	}
}

func TestSender_Send_RejectedOn403(t *testing.T) {
	srv, _ := pushTestServer(t, http.StatusForbidden, "")
	s := newSenderForTest(t, srv.client)
	res, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/bad-vapid"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res.Outcome != OutcomeRejected {
		t.Fatalf("outcome=%v", res.Outcome)
	}
}

func TestSender_Send_UsesConfiguredMailtoSubject(t *testing.T) {
	claimsCh := make(chan claimsResult, 1)
	srv := newPushTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := parseVAPIDClaims(r.Header.Get("Authorization"))
		claimsCh <- claimsResult{claims: claims, err: err}
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))

	s := newSenderForTest(t, srv.client)
	_, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/vapid"), []byte(`{}`))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	result := <-claimsCh
	if result.err != nil {
		t.Fatalf("parse auth header: %v", result.err)
	}
	claims := result.claims
	if claims["sub"] != "mailto:webmaster@example.com" {
		t.Fatalf("sub=%v, want mailto:webmaster@example.com", claims["sub"])
	}
}

func TestSender_Send_AllowsConcurrentUse(t *testing.T) {
	const sends = 32
	var calls atomic.Int64
	srv := newPushTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))

	s := newSenderForTest(t, srv.client)
	subs := make([]pushsub.Record, sends)
	for i := range subs {
		subs[i] = newSubscription(t, srv.URL+"/push/concurrent")
	}

	errCh := make(chan error, sends)
	var wg sync.WaitGroup
	for _, sub := range subs {
		wg.Add(1)
		go func(sub pushsub.Record) {
			defer wg.Done()
			res, err := s.Send(context.Background(), sub, []byte(`{}`))
			if err != nil {
				errCh <- err
				return
			}
			if res.Outcome != OutcomeDelivered || res.StatusCode != http.StatusCreated {
				errCh <- errors.New("unexpected send result")
			}
		}(sub)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != sends {
		t.Fatalf("calls=%d, want %d", got, sends)
	}
}

func TestSender_Send_RejectsBadKeyMaterial(t *testing.T) {
	s := newSenderForTest(t)
	bad := newSubscription(t, "https://push.example/x")
	bad.Auth = []byte("short")
	_, err := s.Send(context.Background(), bad, []byte(`{}`))
	if err == nil {
		t.Fatal("expected error for malformed key material")
	}
}

func TestSender_Send_RejectsEmptyEndpoint(t *testing.T) {
	s := newSenderForTest(t)
	rec := newSubscription(t, "")
	_, err := s.Send(context.Background(), rec, []byte(`{}`))
	if err == nil {
		t.Fatal("expected error for empty endpoint")
	}
}

func TestNewSender_RejectsBadVAPID(t *testing.T) {
	if _, err := NewSender(SenderConfig{}); err == nil {
		t.Fatal("expected error for empty VAPID")
	}
}

func TestParseRetryAfter(t *testing.T) {
	cases := map[string]time.Duration{
		"":                              0,
		"  ":                            0,
		"0":                             0,
		"-5":                            0,
		"abc":                           0,
		"60":                            60 * time.Second,
		" 30 ":                          30 * time.Second,
		"Wed, 21 Oct 2099 07:28:00 GMT": time.Until(mustHTTPTime("Wed, 21 Oct 2099 07:28:00 GMT")),
	}
	for raw, want := range cases {
		got := parseRetryAfter(raw)
		// Allow a 1-second drift on the time-based case for clock
		// skew between the test's Now and the parser's Now.
		if want > time.Hour {
			diff := got - want
			if diff < -time.Second || diff > time.Second {
				t.Fatalf("%q: got %v, want %v", raw, got, want)
			}
		} else if got != want {
			t.Fatalf("%q: got %v, want %v", raw, got, want)
		}
	}
}

func mustHTTPTime(s string) time.Time {
	t, err := http.ParseTime(s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestCloseResponseBody_DrainsAndCloses(t *testing.T) {
	body := &trackingBody{reader: strings.NewReader("leftover")}
	closeResponseBody(&http.Response{Body: body})
	if !body.closed.Load() {
		t.Fatal("body was not closed")
	}
	if body.reader.Len() != 0 {
		t.Fatalf("body still has %d unread bytes", body.reader.Len())
	}
}

type trackingBody struct {
	reader *strings.Reader
	closed atomic.Bool
}

func (b *trackingBody) Read(p []byte) (int, error) { return b.reader.Read(p) }

func (b *trackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

type claimsResult struct {
	claims map[string]any
	err    error
}

func parseVAPIDClaims(header string) (map[string]any, error) {
	if !strings.HasPrefix(header, "vapid ") {
		return nil, fmt.Errorf("authorization=%q, want vapid prefix", header)
	}
	var token string
	for _, part := range strings.Split(strings.TrimPrefix(header, "vapid "), ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "t=") {
			token = strings.TrimPrefix(part, "t=")
			break
		}
	}
	if token == "" {
		return nil, fmt.Errorf("authorization=%q missing token", header)
	}
	segments := strings.Split(token, ".")
	if len(segments) != 3 {
		return nil, fmt.Errorf("token has %d segments, want 3", len(segments))
	}
	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		return nil, fmt.Errorf("decode token payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("decode token claims: %w", err)
	}
	return claims, nil
}

func TestEncodePayload_EmitsExpectedShape(t *testing.T) {
	var buf bytes.Buffer
	EncodePayload(&buf, "mbox-inbox", "11111111-2222-3333-4444-555555555555", "mailbox_changed")
	got := buf.String()
	want := `{"type":"mailbox_changed","mailbox_id":"mbox-inbox","email_account_id":"11111111-2222-3333-4444-555555555555"}`
	if got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestEncodePayload_EscapesQuotesAndControlBytes(t *testing.T) {
	var buf bytes.Buffer
	EncodePayload(&buf, "weird\"id"+"\n", "acct\\01", "kind")
	got := buf.String()
	if !strings.Contains(got, `"weird\"id\n"`) {
		t.Fatalf("missing escaped mailbox_id: %s", got)
	}
	if !strings.Contains(got, `"acct\\01"`) {
		t.Fatalf("missing escaped account id: %s", got)
	}
}

func TestSender_Send_HonoursContext(t *testing.T) {
	client := &http.Client{Transport: pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	s := newSenderForTest(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := s.Send(ctx, newSubscription(t, "http://push.test/push/slow"), []byte(`{}`))
	if err == nil {
		t.Fatal("expected context deadline error")
	}
}

func TestSender_TTLHeaderUsesConfiguredValue(t *testing.T) {
	srv := newPushTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ttl := r.Header.Get("TTL")
		if ttl != strconv.Itoa(int(DefaultPushTTL/time.Second)) {
			t.Errorf("TTL=%q, want %d", ttl, int(DefaultPushTTL/time.Second))
		}
		w.WriteHeader(http.StatusCreated)
	}))
	s := newSenderForTest(t, srv.client)
	if _, err := s.Send(context.Background(), newSubscription(t, srv.URL+"/push/ttl"), []byte(`{}`)); err != nil {
		t.Fatalf("send: %v", err)
	}
}
