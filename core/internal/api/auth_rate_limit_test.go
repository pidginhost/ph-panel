package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
)

func TestAuthLogin_IPv6SubnetLockout_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	for _, proxied := range []bool{false, true} {
		t.Run(fmt.Sprintf("proxied=%t", proxied), func(t *testing.T) {
			db, redis := skipIfNoServices(t)
			t.Cleanup(func() {
				require.NoError(t, redis.Close())
				require.NoError(t, db.Close())
			})
			userID, username := seedUser(t, db, "owner")
			t.Cleanup(func() {
				require.NoError(t, redis.RevokeAllSessions(context.Background(), userID))
			})
			// Start from the loaded defaults: NewRouter needs every limiter
			// window set, and a bare Config panics while wiring.
			cfg := config.Load()
			cfg.JWTSecret = uuid.NewString()
			cfg.JWTSecretPrevious = ""
			cfg.JWTAccessTTL = time.Minute
			cfg.JWTRefreshTTL = time.Hour
			// Disable the coarse limiter to prove the login counter refuses requests.
			cfg.IPRateLimitPerMinute = 0
			const proxyIP = "192.0.2.10"
			if proxied {
				cfg.TrustedProxies = []string{proxyIP + "/32"}
			}
			hooks := NewShutdownHooks()
			router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg, OnShutdown: hooks})
			t.Cleanup(hooks.Run)

			// Separate Redis buckets keep repeated runs independent of earlier lockouts.
			id := uuid.New()
			third := uint16(id[0])<<8 | uint16(id[1])
			fourth := uint16(id[2])<<8 | uint16(id[3])
			subnet := fmt.Sprintf("2001:db8:%x:%x", third, fourth)
			otherSubnet := fmt.Sprintf("2001:db8:%x:%x", third, fourth^1)
			counterKey := func(prefix string) string {
				return netip.MustParsePrefix(prefix + "::/64").String()
			}
			for _, prefix := range []string{subnet, otherSubnet} {
				t.Cleanup(func() {
					require.NoError(t, redis.ResetLoginFailures(context.Background(), counterKey(prefix), username))
				})
			}
			failures := func(prefix string, want int64) {
				t.Helper()
				got, err := redis.LoginFailures(t.Context(), counterKey(prefix))
				require.NoError(t, err)
				require.Equal(t, want, got)
			}
			attempt := func(ip, password string) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(loginRequest{Username: username, Password: password})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.RemoteAddr = net.JoinHostPort(ip, "4000")
				if proxied {
					req.RemoteAddr = net.JoinHostPort(proxyIP, "4000")
					req.Header.Set("X-Forwarded-For", ip)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}

			for i := 1; i <= loginMaxFailures; i++ {
				rec := attempt(fmt.Sprintf("%s::%x", subnet, i), "wrong-password")
				require.Equal(t, http.StatusUnauthorized, rec.Code)
				require.Contains(t, rec.Body.String(), "invalid_credentials")
				failures(subnet, int64(i))
			}
			for _, password := range []string{"wrong-password", "testpass123"} {
				rec := attempt(subnet+":ffff::99", password)
				require.Equal(t, http.StatusTooManyRequests, rec.Code)
				require.Contains(t, rec.Body.String(), "too many failed attempts")
				failures(subnet, int64(loginMaxFailures))
			}

			rec := attempt(otherSubnet+"::1", "wrong-password")
			require.Equal(t, http.StatusUnauthorized, rec.Code)
			failures(otherSubnet, 1)
			rec = attempt(otherSubnet+"::2", "testpass123")
			require.Equal(t, http.StatusOK, rec.Code)
			var response struct {
				Data tokenResponse `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
			require.NotEmpty(t, response.Data.AccessToken)
			failures(otherSubnet, 0)
			failures(subnet, int64(loginMaxFailures))

			sessions, err := redis.ListSessions(t.Context(), userID)
			require.NoError(t, err)
			require.Len(t, sessions, 1)
			require.Equal(t, otherSubnet+"::2", sessions[0].IP)
		})
	}
}
