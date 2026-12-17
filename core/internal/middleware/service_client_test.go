package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

type testServiceAuth struct {
	client     models.ServiceClient
	credential models.ServiceCredential
	secret     string
	used       uuid.UUID
	lookups    int
	err        error
}

func newTestServiceAuth() *testServiceAuth {
	c := models.ServiceClient{ID: uuid.New()}
	return &testServiceAuth{
		client:     c,
		credential: models.ServiceCredential{ID: uuid.New(), ClientID: c.ID, AllowedCIDRs: []string{"192.0.2.0/24"}},
		secret:     "phsv_" + base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
	}
}

func (s *testServiceAuth) FindCredential(_ context.Context, hash [32]byte) (*models.ServiceClient, *models.ServiceCredential, error) {
	s.lookups++
	if hash != sha256.Sum256([]byte(s.secret)) {
		return nil, nil, nil
	}
	return &s.client, &s.credential, s.err
}

func (s *testServiceAuth) MarkCredentialUsed(_ context.Context, id uuid.UUID) error {
	s.used = id
	return nil
}

func serveService(h http.Handler, token, ip string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/service/v1/nodes", nil)
	r.RemoteAddr = ip + ":443"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

var serviceOK = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

func TestServiceClientAuth(t *testing.T) {
	store := newTestServiceAuth()
	jwt, err := auth.GenerateAccessToken("test", time.Hour, uuid.New(), "test@example.invalid", "test", "owner", 1)
	require.NoError(t, err)
	api, _, err := auth.GenerateAPIToken()
	require.NoError(t, err)
	h := TrustedRealIP([]string{"10.0.0.1"})(ServiceClientAuth(store, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, cred, ok := ServiceClientFromCtx(r.Context())
		require.True(t, ok)
		assert.Equal(t, &store.client, client)
		assert.Equal(t, store.credential.ID, cred)
		assert.Equal(t, "test", ServiceOnBehalfOf(r.Context()))
		assert.Equal(t, uuid.Nil, UserIDFromCtx(r.Context()))
		w.WriteHeader(http.StatusNoContent)
	})))
	goodIP := "192.0.2.5"
	missing := serveService(h, "", goodIP)
	require.Equal(t, 401, missing.Code)
	require.JSONEq(t, `{"code":"invalid_credential","message":"Invalid service credential."}`, missing.Body.String())
	invalid := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, 401, rec.Code)
		require.Equal(t, missing.Body.String(), rec.Body.String())
		require.Equal(t, uuid.Nil, store.used)
	}
	invalid(serveService(h, "phsv_"+strings.Repeat("B", 42)+"A", goodIP))
	invalid(serveService(h, jwt, goodIP))
	invalid(serveService(h, api, goodIP))
	invalid(serveService(h, store.secret, "198.51.100.1"))
	invalid(serveService(h, store.secret, "10.0.0.1", "X-Forwarded-For", goodIP+", 198.51.100.1"))
	expired := time.Now().Add(-time.Hour)
	store.credential.ExpiresAt = &expired
	invalid(serveService(h, store.secret, goodIP))
	store.credential.ExpiresAt = nil
	store.credential.RevokedAt = &expired
	invalid(serveService(h, store.secret, goodIP))
	store.credential.RevokedAt = nil
	store.client.Paused = true
	rec := serveService(h, store.secret, goodIP)
	require.Equal(t, 403, rec.Code)
	require.Contains(t, rec.Body.String(), "client_paused")
	invalid(serveService(h, store.secret, "198.51.100.1"))
	store.client.Paused = false
	store.err = errors.New("database offline")
	require.Equal(t, 503, serveService(h, store.secret, goodIP).Code)
	store.err = nil
	for _, bad := range []string{strings.Repeat("a", 65), "invalid\tname", "bad\xff"} {
		require.Equal(t, 422, serveService(h, store.secret, goodIP, "X-On-Behalf-Of", bad).Code)
	}
	require.Equal(t, 422, serveService(h, store.secret, goodIP, "X-On-Behalf-Of", "a", "X-On-Behalf-Of", "b").Code)
	require.Equal(t, 204, serveService(h, store.secret, "10.0.0.1", "X-Forwarded-For", goodIP, "X-On-Behalf-Of", "test").Code)
	require.Equal(t, store.credential.ID, store.used)
}

func TestServiceCredentialOutsideServiceAPI(t *testing.T) {
	store := newTestServiceAuth()
	secrets := []string{"jwt-test"}
	for path, gate := range map[string]func(http.Handler) http.Handler{
		"/api/admin":    Authenticator(secrets, nil, nil),
		"/api/reseller": Authenticator(secrets, nil, nil),
		"/api/account":  APITokenAuthenticator(nil, nil, secrets, nil),
		"/api/internal": ServiceTokenAuth("internal-test"),
	} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+store.secret)
		w := httptest.NewRecorder()
		gate(serviceOK).ServeHTTP(w, r)
		require.Equal(t, 401, w.Code, path)
	}
}

type offlineServiceRedis struct{}

func (offlineServiceRedis) ServiceAttempts(context.Context, string) (int64, error) {
	return 0, errors.New("redis unavailable")
}

func (offlineServiceRedis) RecordServiceAttempt(context.Context, string, time.Duration) (int64, error) {
	return 0, errors.New("redis unavailable")
}

func TestServiceClientLimitsWhenRedisUnavailable(t *testing.T) {
	store := newTestServiceAuth()
	h := PerIPRateLimit(600, time.Minute, "/api/service/")(serviceClientAuth(store, offlineServiceRedis{})(serviceOK))
	for i := range 1200 {
		if i == 700 {
			store.credential.ID = uuid.New()
		}
		require.Equal(t, 204, serveService(h, store.secret, "192.0.2.1").Code, i)
	}
	rec := serveService(h, store.secret, "192.0.2.2")
	require.Equal(t, 429, rec.Code)
	require.Equal(t, "60", rec.Header().Get("Retry-After"))
	require.Contains(t, rec.Body.String(), "rate_limit")
	store.client.ID = uuid.New()
	store.credential.ClientID = store.client.ID
	require.Equal(t, 204, serveService(h, store.secret, "192.0.2.1").Code)
	for range 30 {
		require.Equal(t, 401, serveService(h, "", "192.0.2.1").Code)
	}
	before := store.lookups
	rec = serveService(h, "phsv_"+strings.Repeat("X", 43), "192.0.2.1")
	require.Equal(t, before, store.lookups, "the 31st attempt must not hit the database")
	require.Equal(t, 429, rec.Code)
	require.Equal(t, "60", rec.Header().Get("Retry-After"))
	require.Equal(t, 204, serveService(h, store.secret, "192.0.2.2").Code)
}

func TestServicePathExemptionOnly(t *testing.T) {
	h := PerIPRateLimit(1, time.Minute, "/api/service/")(serviceOK)
	for _, path := range []string{"/api/service/v1/nodes", "/api/service/v1/nodes", "/api/service", "/api/service-admin", "/api/account"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if path == "/api/service-admin" || path == "/api/account" {
			require.Equal(t, 429, w.Code, path)
		} else {
			require.Equal(t, 204, w.Code, path)
		}
	}
}

func TestServiceClientLimitsSharedBetweenReplicas(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	url := os.Getenv("REDIS_URL")
	if url == "" {
		url = "redis://localhost:6379/0"
	}
	redis, err := redis_store.Connect(url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, redis.Close()) })
	store := newTestServiceAuth()
	a := ServiceClientAuth(store, redis)(serviceOK)
	b := ServiceClientAuth(store, redis)(serviceOK)
	ip := "[" + netip.AddrFrom16(uuid.New()).String() + "]"
	for range 15 {
		require.Equal(t, 401, serveService(a, "", ip).Code)
		require.Equal(t, 401, serveService(b, "", ip).Code)
	}
	require.Equal(t, 429, serveService(a, store.secret, ip).Code)
	require.Zero(t, store.lookups, "shared counter must prevent further lookups")
	require.Equal(t, 429, serveService(b, "", ip).Code)
	for range 600 {
		require.Equal(t, 204, serveService(a, store.secret, "192.0.2.1").Code)
		require.Equal(t, 204, serveService(b, store.secret, "192.0.2.1").Code)
	}
	require.Equal(t, 429, serveService(a, store.secret, "192.0.2.1").Code)
	require.Equal(t, 429, serveService(b, store.secret, "192.0.2.1").Code)
}

type stuckCounter struct{}

func (stuckCounter) ServiceAttempts(ctx context.Context, _ string) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}
func (stuckCounter) RecordServiceAttempt(ctx context.Context, _ string, _ time.Duration) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}
func TestServiceSharedFallback(t *testing.T) {
	store := newTestServiceAuth()
	auth := ServiceClientAuth(store, nil)
	listeners := []http.Handler{auth(serviceOK), auth(serviceOK)}
	for i := range 30 {
		require.Equal(t, 401, serveService(listeners[i%2], "bad", "192.0.2.17").Code)
	}
	require.Equal(t, 429, serveService(listeners[0], "bad", "192.0.2.17").Code)
	start := time.Now()
	require.Equal(t, 204, serveService(serviceClientAuth(store, stuckCounter{})(serviceOK), store.secret, "192.0.2.5").Code)
	require.Less(t, time.Since(start), time.Second)
}
