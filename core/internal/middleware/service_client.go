package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

type serviceIdentity struct {
	client     *models.ServiceClient
	credential uuid.UUID
	onBehalfOf string
}

const serviceKey contextKey = "service_client"

func ServiceClientFromCtx(ctx context.Context) (*models.ServiceClient, uuid.UUID, bool) {
	identity, ok := ctx.Value(serviceKey).(serviceIdentity)
	return identity.client, identity.credential, ok
}

func ServiceOnBehalfOf(ctx context.Context) string {
	identity, _ := ctx.Value(serviceKey).(serviceIdentity)
	return identity.onBehalfOf
}

type serviceCredentialStore interface {
	FindCredential(context.Context, [32]byte) (*models.ServiceClient, *models.ServiceCredential, error)
	MarkCredentialUsed(context.Context, uuid.UUID) error
}

type serviceCounter interface {
	ServiceAttempts(context.Context, string) (int64, error)
	RecordServiceAttempt(context.Context, string, time.Duration) (int64, error)
}

// ServiceClientAuth runs after TrustedRealIP, only on the service routes.
func ServiceClientAuth(store serviceCredentialStore, redis *redis_store.Store) func(http.Handler) http.Handler {
	if redis == nil {
		return serviceClientAuth(store, nil)
	}
	return serviceClientAuth(store, redis)
}

func serviceClientAuth(store serviceCredentialStore, redis serviceCounter) func(http.Handler) http.Handler {
	failures := NewIPRateLimiter(30, time.Minute)
	requests := NewIPRateLimiter(1200, time.Minute)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			budget, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			failureKey := "failure:" + RateLimitKey(r.RemoteAddr)
			if serviceAddressBlocked(budget, redis, failures, failureKey) {
				serviceRateLimited(w)
				return
			}
			token := extractBearerToken(r)
			var client *models.ServiceClient
			var credential *models.ServiceCredential
			if len(token) == 48 && strings.HasPrefix(token, "phsv_") && len(r.Header.Values("Authorization")) == 1 {
				var err error
				client, credential, err = store.FindCredential(ctx, sha256.Sum256([]byte(token)))
				if err != nil {
					slog.ErrorContext(ctx, "service credential lookup failed", "error", err)
					serviceError(w, http.StatusServiceUnavailable, "auth_unavailable", "Authentication unavailable.")
					return
				}
			}
			if client == nil || credential == nil || credential.RevokedAt != nil ||
				(credential.ExpiresAt != nil && !credential.ExpiresAt.After(time.Now())) ||
				!tokenAllowsRequestIP(credential.AllowedCIDRs, r.RemoteAddr) {
				if !allowServiceRequest(budget, w, redis, failures, failureKey) {
					return
				}
				serviceError(w, http.StatusUnauthorized, "invalid_credential", "Invalid service credential.")
				return
			}
			if !allowServiceRequest(budget, w, redis, requests, "client:"+client.ID.String()) {
				return
			}
			if client.Paused {
				serviceError(w, http.StatusForbidden, "client_paused", "Service client paused.")
				return
			}

			behalf := r.Header.Get("X-On-Behalf-Of")
			if len(r.Header.Values("X-On-Behalf-Of")) > 1 || !utf8.ValidString(behalf) ||
				utf8.RuneCountInString(behalf) > 64 || strings.IndexFunc(behalf, unicode.IsControl) >= 0 {
				serviceError(w, http.StatusUnprocessableEntity, "invalid_on_behalf_of", "X-On-Behalf-Of may contain at most 64 characters and no control characters.")
				return
			}
			if err := store.MarkCredentialUsed(ctx, credential.ID); err != nil {
				slog.ErrorContext(ctx, "record service credential use", "error", err)
				serviceError(w, http.StatusServiceUnavailable, "auth_unavailable", "Authentication unavailable.")
				return
			}
			identity := serviceIdentity{client: client, credential: credential.ID, onBehalfOf: behalf}
			next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, serviceKey, identity)))
		})
	}
}

func serviceAddressBlocked(ctx context.Context, redis serviceCounter, local *IPRateLimiter, key string) bool {
	if local.exhausted(key) {
		return true
	}
	if redis == nil {
		return false
	}
	count, err := redis.ServiceAttempts(ctx, key)
	return err == nil && count >= int64(local.limit)
}

func allowServiceRequest(ctx context.Context, w http.ResponseWriter, redis serviceCounter, local *IPRateLimiter, key string) bool {
	// Count locally even while Redis is healthy so an outage does not
	// grant another full minute's budget to callers on this process.
	allowed := local.allow(key)
	if redis != nil {
		if count, err := redis.RecordServiceAttempt(ctx, key, local.window); err == nil {
			allowed = allowed && count <= int64(local.limit)
		}
	}
	if !allowed {
		serviceRateLimited(w)
	}
	return allowed
}

func serviceRateLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	serviceError(w, http.StatusTooManyRequests, "rate_limit", "Service API rate limit exceeded.")
}

func serviceError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message}) //nolint:errcheck
}
