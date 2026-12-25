package redis_store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Store wraps a Redis client for session and token management.
type Store struct {
	client *redis.Client
}

// Connect creates a new Redis store from a URL.
func Connect(redisURL string) (*Store, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	// Respect deadlines on commands with a short fallback budget.
	opts.ContextTimeoutEnabled = true
	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return &Store{client: client}, nil
}

// Close closes the Redis connection.
func (s *Store) Close() error {
	return s.client.Close()
}

// HashToken returns a SHA-256 hash of a token string.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// --- Access-token blocklist (per jti) ---
//
// The auth middleware checks every authenticated request against
// this set; logout / forced-revoke writes the jti here with a TTL
// equal to the token's remaining lifetime. The blocklist is
// strictly add-only; entries auto-expire so we never accumulate
// dead jtis past their useful lifetime.

// BlockAccessToken marks a JWT id (`jti`) as revoked. ttl should
// match the token's remaining lifetime — Redis drops the key once
// the token would have expired anyway.
func (s *Store) BlockAccessToken(ctx context.Context, jti string, ttl time.Duration) error {
	if jti == "" || ttl <= 0 {
		return nil
	}
	return s.client.Set(ctx, "jwt_block:"+jti, "1", ttl).Err()
}

// Check the blocklist and session together: cleanup can remove the access
// record after writing its blocklist entry, so separate reads could miss both.
var accessBlockedScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
	return 1
end
local record = redis.call('GET', KEYS[2])
if not record then
	return 0
end
local access = cjson.decode(record)
if not access.sid or access.sid == '' then
	return 1
end
return 1 - redis.call('EXISTS', ARGV[1] .. access.sid)
`)

// IsAccessTokenBlocked also refuses tokens of ended sessions, even if
// revocation's per-token cleanup failed or the process stopped during it.
func (s *Store) IsAccessTokenBlocked(ctx context.Context, userID uuid.UUID, jti string) (bool, error) {
	if jti == "" {
		return false, nil
	}
	v, err := accessBlockedScript.Run(ctx, s.client,
		[]string{"jwt_block:" + jti, accessKey(userID, jti)}, refreshKey(userID, "")).Int()
	if err != nil {
		return false, err
	}
	return v > 0, nil
}

// --- Admin mutation rate-limit (per-user fixed window) ---
//
// A leaked admin/owner JWT could otherwise be used to script
// abuse against the panel — bulk-deleting plans, creating
// thousands of providers, etc. A coarse "60 mutations/minute"
// cap blocks scripts without inconveniencing a real
// operator. Per-user, not per-IP, because admins legitimately
// share egress IPs through corporate VPNs.

// RecordAdminMutation increments the per-user mutation counter
// inside a fixed window and returns the post-increment count so
// the gate can decide whether to refuse. ExpireNX sets the expiry
// only when the first mutation creates the key: renewing it on
// every hit would keep a caller that retries after a refusal
// locked out for as long as it keeps retrying.
func (s *Store) RecordAdminMutation(ctx context.Context, userID uuid.UUID, window time.Duration) (int64, error) {
	key := "admin_mut:" + userID.String()
	pipe := s.client.TxPipeline()
	incr := pipe.Incr(ctx, key)
	pipe.ExpireNX(ctx, key, window)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return incr.Val(), nil
}

// --- Login rate-limit (per-source-IP) ---
//
// Redis is the right backing store for this so a multi-replica
// panel deployment shares failure counts; an in-memory limiter
// would let an attacker rotate replicas to multiply the lockout
// budget. An address has one budget, counted per username in a hash, so
// a correct login gives back only the failures of its own username.

func loginFailuresKey(ip string) string { return "login_failures:" + ip }

// A pending check has a unique field. Only a completed failure gets the
// username prefix. Field values are absolute deadlines on Redis's clock.
var reserveLoginScript = redis.NewScript(`
if redis.call('HLEN', KEYS[1]) >= tonumber(ARGV[2]) then
 return {}
end
local now = redis.call('TIME')
local deadline = now[1] * 1000 + math.floor(now[2] / 1000) + tonumber(ARGV[3])
redis.call('HSET', KEYS[1], ARGV[1], deadline)
redis.call('PEXPIREAT', KEYS[1], deadline)
return redis.call('HKEYS', KEYS[1])
`)

type LoginAttempt struct {
	key, id, prefix string
	earlier         []string
}

// ReserveLoginAttempt returns nil at the limit. Snapshot only completed
// failures so a successful check cannot clear concurrent guesses.
func (s *Store) ReserveLoginAttempt(ctx context.Context, ip, username string, limit int, window time.Duration) (*LoginAttempt, error) {
	a := &LoginAttempt{key: loginFailuresKey(ip), id: uuid.NewString(), prefix: HashToken(username) + ":"}
	fields, err := reserveLoginScript.Run(ctx, s.client, []string{a.key}, a.id, limit, window.Milliseconds()).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("reserve login attempt: %w", err)
	}
	if len(fields) == 0 {
		return nil, nil
	}
	a.earlier = loginFields(fields, a.prefix)
	return a, nil
}

func loginFields(fields []string, prefix string) []string {
	return slices.DeleteFunc(fields, func(field string) bool { return !strings.HasPrefix(field, prefix) })
}

// Renaming the field keeps the charge without recreating an expired key.
var failLoginScript = redis.NewScript(`
local deadline = redis.call('HGET', KEYS[1], ARGV[1])
if deadline then
 redis.call('HSET', KEYS[1], ARGV[2], deadline)
 redis.call('HDEL', KEYS[1], ARGV[1])
end
return 1
`)

func (s *Store) FailLoginAttempt(ctx context.Context, a *LoginAttempt) error {
	return failLoginScript.Run(ctx, s.client, []string{a.key}, a.id, a.prefix+a.id).Err()
}

// Removing a successful check must not extend other users' failures.
// The latest remaining deadline determines the sliding window.
var releaseLoginScript = redis.NewScript(`
if redis.call('HDEL', KEYS[1], unpack(ARGV)) > 0 then
 local latest = 0
 for _, deadline in ipairs(redis.call('HVALS', KEYS[1])) do
  latest = math.max(latest, tonumber(deadline))
 end
 if latest > 0 then redis.call('PEXPIREAT', KEYS[1], latest) end
end
return 1
`)

// ReleaseLoginAttempt refunds this check. Only an active user's correct
// password also clears earlier failures for the exact username.
func (s *Store) ReleaseLoginAttempt(ctx context.Context, a *LoginAttempt, clearEarlier bool) error {
	fields := []string{a.id}
	if clearEarlier {
		fields = append(fields, a.earlier...)
	}
	return releaseLoginScript.Run(ctx, s.client, []string{a.key}, fields).Err()
}

// LoginFailures includes pending checks against the address.
func (s *Store) LoginFailures(ctx context.Context, ip string) (int64, error) {
	return s.client.HLen(ctx, loginFailuresKey(ip)).Result()
}

// ResetLoginFailures clears completed failures for one username.
func (s *Store) ResetLoginFailures(ctx context.Context, ip, username string) error {
	key := loginFailuresKey(ip)
	fields, err := s.client.HKeys(ctx, key).Result()
	if err != nil {
		return err
	}
	matches := loginFields(fields, HashToken(username)+":")
	if len(matches) == 0 {
		return nil
	}
	return releaseLoginScript.Run(ctx, s.client, []string{key}, matches).Err()
}

// RecordCredentialAttempt reserves a password check in a per-user fixed
// window shared by all profile routes. ExpireNX keeps denied attempts from
// extending the lockout, and MULTI makes the increment and expiry atomic.
func (s *Store) RecordCredentialAttempt(ctx context.Context, userID uuid.UUID, window time.Duration) (int64, error) {
	return s.reserveAttempt(ctx, "credential_attempt:"+userID.String(), window)
}

// RecordTwoFactorAttempt reserves a second-factor code check in a per-user
// fixed window shared by login and the 2FA management routes. It is kept
// apart from the password budget so neither can lock out the other.
func (s *Store) RecordTwoFactorAttempt(ctx context.Context, userID uuid.UUID, window time.Duration) (int64, error) {
	return s.reserveAttempt(ctx, "2fa_attempt:"+userID.String(), window)
}

// ResetTwoFactorAttempts clears the user's second-factor budget after a
// correct code.
func (s *Store) ResetTwoFactorAttempts(ctx context.Context, userID uuid.UUID) error {
	return s.client.Del(ctx, "2fa_attempt:"+userID.String()).Err()
}

// RecordServiceAttempt shares the service API budgets between replicas.
// The key distinguishes client requests from failed sign-ins by address.
func (s *Store) RecordServiceAttempt(ctx context.Context, key string, window time.Duration) (int64, error) {
	return s.reserveAttempt(ctx, "service_attempt:"+key, window)
}

func (s *Store) ServiceAttempts(ctx context.Context, key string) (int64, error) {
	v, err := s.client.Get(ctx, "service_attempt:"+key).Int64()
	if err == redis.Nil {
		return 0, nil
	}
	return v, err
}

func (s *Store) reserveAttempt(ctx context.Context, key string, window time.Duration) (int64, error) {
	pipe := s.client.TxPipeline()
	incr := pipe.Incr(ctx, key)
	pipe.ExpireNX(ctx, key, window)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("reserve credential check: %w", err)
	}
	return incr.Val(), nil
}

// --- Browser sessions ---
//
// A session starts at sign-in and lasts as long as its refresh chain.
// Three kinds of key hold it:
//
//	refresh:<userID>:<sessionID>  hash of the session's current refresh
//	                              token, for the refresh token's lifetime
//	sess:<userID>:<sessionID>     the Session the "Sessions" page lists,
//	                              for the same lifetime
//	access:<userID>:<jti>         the session one access token belongs to,
//	                              for that token's lifetime
//
// Refresh tokens carry their session id, so a refresh compares and swaps
// the one refresh key of its session. Ending a session deletes its refresh
// and session keys first, so a refresh racing the revoke either fails or
// has already recorded the access token it issued where the revoke then
// finds and blocklists it.

// Session is one signed-in browser, as the "Sessions" page shows it. IP
// and UserAgent are those of the latest sign-in or refresh; the caller
// truncates free-text user agents.
type Session struct {
	ID         string    `json:"sid"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	// ExpiresAt is when the current refresh token expires. A session that
	// is not refreshed by then ends.
	ExpiresAt time.Time `json:"expires_at"`
}

// AccessToken is one access token a session issued. The store sets
// SessionID.
type AccessToken struct {
	JTI       string    `json:"jti"`
	SessionID string    `json:"sid"`
	ExpiresAt time.Time `json:"expires_at"`
}

func refreshKey(userID uuid.UUID, sessionID string) string {
	return fmt.Sprintf("refresh:%s:%s", userID, sessionID)
}

func sessKey(userID uuid.UUID, sessionID string) string {
	return fmt.Sprintf("sess:%s:%s", userID, sessionID)
}

func accessKey(userID uuid.UUID, jti string) string {
	return fmt.Sprintf("access:%s:%s", userID, jti)
}

// encodeSession returns the record of sess and how long it lives: until
// its refresh token expires.
func encodeSession(sess Session) ([]byte, time.Duration, error) {
	ttl := time.Until(sess.ExpiresAt)
	if sess.ID == "" || ttl <= 0 {
		return nil, 0, errors.New("session record needs an id and a future expiry")
	}
	body, err := json.Marshal(sess)
	if err != nil {
		return nil, 0, fmt.Errorf("encode session %s: %w", sess.ID, err)
	}
	return body, ttl, nil
}

// encodeAccessToken returns the record of at and how long it lives: until
// the token expires.
func encodeAccessToken(at AccessToken) ([]byte, time.Duration, error) {
	ttl := time.Until(at.ExpiresAt)
	if at.JTI == "" || at.SessionID == "" || ttl <= 0 {
		return nil, 0, errors.New("access token record needs a jti, a session and a future expiry")
	}
	body, err := json.Marshal(at)
	if err != nil {
		return nil, 0, fmt.Errorf("encode access token %s: %w", at.JTI, err)
	}
	return body, ttl, nil
}

// StartSession records a new session with its first refresh token and the
// access token issued with it, in one transaction.
func (s *Store) StartSession(ctx context.Context, userID uuid.UUID, sess Session, access AccessToken, refreshHash string) error {
	access.SessionID = sess.ID
	sessBody, ttl, err := encodeSession(sess)
	if err != nil {
		return err
	}
	accessBody, accessTTL, err := encodeAccessToken(access)
	if err != nil {
		return err
	}
	pipe := s.client.TxPipeline()
	pipe.Set(ctx, refreshKey(userID, sess.ID), refreshHash, ttl)
	pipe.Set(ctx, sessKey(userID, sess.ID), sessBody, ttl)
	pipe.Set(ctx, accessKey(userID, access.JTI), accessBody, accessTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("start session %s: %w", sess.ID, err)
	}
	return nil
}

// Rotation is the outcome of presenting a refresh token.
type Rotation int

const (
	// RotationRefused: the session ended or never existed.
	RotationRefused Rotation = iota
	// Rotated: the token was current and is now replaced.
	Rotated
	// RotationReused: the token was replaced before, so a copy of it is
	// in other hands. The session has been ended.
	RotationReused
)

// rotateScript swaps a session's refresh token only while the presented
// one is still current, and updates the session and records the new
// access token in the same step. A presented token that is no longer
// current was rotated before: the script ends the session at once, so no
// later rotation of it can succeed.
var rotateScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if not current then
	return 0
end
if current ~= ARGV[1] then
	redis.call('DEL', KEYS[1], KEYS[2])
	return 2
end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
redis.call('SET', KEYS[2], ARGV[4], 'PX', ARGV[3])
redis.call('SET', KEYS[3], ARGV[5], 'PX', ARGV[6])
return 1
`)

// RotateSession replaces the refresh token oldHash of session next.ID with
// newHash, takes the session's latest activity from next and records the
// access token issued with it. The session keeps its sign-in time.
//
// Refresh tokens are single-use and carry their session id, so the only
// way to present a token of a live session that is not its current one is
// to present one that was already rotated. That is reuse: the session is
// ended, every access token it issued included, and RotationReused is
// returned. Two refreshes racing with one token are reuse too: one wins,
// then the session ends. The check and the swap are one script.
func (s *Store) RotateSession(ctx context.Context, userID uuid.UUID, next Session, access AccessToken, oldHash, newHash string) (Rotation, error) {
	var current Session
	found, err := s.readJSON(ctx, sessKey(userID, next.ID), &current)
	if err != nil || !found {
		return RotationRefused, err
	}
	next.CreatedAt = current.CreatedAt
	access.SessionID = next.ID
	sessBody, ttl, err := encodeSession(next)
	if err != nil {
		return RotationRefused, err
	}
	accessBody, accessTTL, err := encodeAccessToken(access)
	if err != nil {
		return RotationRefused, err
	}
	keys := []string{refreshKey(userID, next.ID), sessKey(userID, next.ID), accessKey(userID, access.JTI)}
	outcome, err := rotateScript.Run(ctx, s.client, keys,
		oldHash, newHash, ttl.Milliseconds(), sessBody, accessBody, accessTTL.Milliseconds()).Int()
	if err != nil {
		return RotationRefused, fmt.Errorf("rotate session %s: %w", next.ID, err)
	}
	switch Rotation(outcome) {
	case Rotated:
		return Rotated, nil
	case RotationReused:
		if err := s.revokeAccessTokens(ctx, userID, func(sid string) bool { return sid == next.ID }); err != nil {
			return RotationReused, fmt.Errorf("end reused session %s: %w", next.ID, err)
		}
		return RotationReused, nil
	default:
		return RotationRefused, nil
	}
}

// bindScript records an access token for a session only while the
// session can still refresh.
var bindScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then
	return 0
end
redis.call('SET', KEYS[2], ARGV[1], 'PX', ARGV[2])
return 1
`)

// BindAccessToken records access token at, minted outside a sign-in or
// refresh, as issued by session sessionID, so ending the session revokes
// it too. App launches use it for the panel token they hand to the app. It
// reports false and records nothing when the session already ended.
func (s *Store) BindAccessToken(ctx context.Context, userID uuid.UUID, sessionID string, at AccessToken) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	at.SessionID = sessionID
	body, ttl, err := encodeAccessToken(at)
	if err != nil {
		return false, err
	}
	keys := []string{refreshKey(userID, sessionID), accessKey(userID, at.JTI)}
	bound, err := bindScript.Run(ctx, s.client, keys, body, ttl.Milliseconds()).Int()
	if err != nil {
		return false, fmt.Errorf("bind access token to session %s: %w", sessionID, err)
	}
	return bound == 1, nil
}

// ListSessions returns every session of userID that can still refresh,
// whether or not one of its access tokens is live. Order is not
// guaranteed; the SPA sorts client-side.
func (s *Store) ListSessions(ctx context.Context, userID uuid.UUID) ([]Session, error) {
	pattern := fmt.Sprintf("sess:%s:*", userID)
	var cursor uint64
	var out []Session
	for {
		keys, next, err := s.client.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return nil, fmt.Errorf("scan sessions: %w", err)
		}
		for _, key := range keys {
			var sess Session
			found, err := s.readJSON(ctx, key, &sess)
			if err != nil {
				return nil, err
			}
			if found {
				out = append(out, sess)
			}
		}
		cursor = next
		if cursor == 0 {
			return out, nil
		}
	}
}

// SessionOf returns the session that issued access token jti, or "" when
// the token is not tracked: it expired, or it was minted outside a
// session.
func (s *Store) SessionOf(ctx context.Context, userID uuid.UUID, jti string) (string, error) {
	var at AccessToken
	found, err := s.readJSON(ctx, accessKey(userID, jti), &at)
	if err != nil || !found {
		return "", err
	}
	return at.SessionID, nil
}

// EndSession ends session sessionID: its refresh token stops working, it
// leaves the list, and every access token it issued is revoked.
func (s *Store) EndSession(ctx context.Context, userID uuid.UUID, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	if err := s.client.Del(ctx, refreshKey(userID, sessionID), sessKey(userID, sessionID)).Err(); err != nil {
		return fmt.Errorf("end session %s: %w", sessionID, err)
	}
	return s.revokeAccessTokens(ctx, userID, func(sid string) bool { return sid == sessionID })
}

// RevokeAllSessions ends every session userID holds. This cleans up Redis
// after the database has invalidated the session version. The scan alone
// cannot revoke a login that authenticated before a password change and
// finishes issuing later.
func (s *Store) RevokeAllSessions(ctx context.Context, userID uuid.UUID) error {
	return s.endSessionsExcept(ctx, userID, "")
}

// RevokeOtherSessions ends every session userID holds except the one that
// issued the access token keepJTI. An unknown current session is an error:
// the caller must not accidentally revoke every session on an email change.
func (s *Store) RevokeOtherSessions(ctx context.Context, userID uuid.UUID, keepJTI string) error {
	keep, err := s.SessionOf(ctx, userID, keepJTI)
	if err != nil {
		return err
	}
	if keep == "" {
		return errors.New("current session is not tracked")
	}
	blocked, err := s.IsAccessTokenBlocked(ctx, userID, keepJTI)
	if err != nil {
		return err
	}
	if blocked {
		return errors.New("current session has ended")
	}
	return s.endSessionsExcept(ctx, userID, keep)
}

// endSessionsExcept ends every session of userID except keepSessionID, if
// set.
func (s *Store) endSessionsExcept(ctx context.Context, userID uuid.UUID, keepSessionID string) error {
	var keep []string
	if keepSessionID != "" {
		keep = []string{refreshKey(userID, keepSessionID), sessKey(userID, keepSessionID)}
	}
	for _, prefix := range []string{"refresh", "sess"} {
		if err := s.deleteKeys(ctx, fmt.Sprintf("%s:%s:*", prefix, userID), keep); err != nil {
			return err
		}
	}
	return s.revokeAccessTokens(ctx, userID, func(sid string) bool {
		return keepSessionID == "" || sid != keepSessionID
	})
}

// deleteKeys deletes every key matching pattern except those in keep.
func (s *Store) deleteKeys(ctx context.Context, pattern string, keep []string) error {
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return fmt.Errorf("scan %s: %w", pattern, err)
		}
		keys = slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(keep, key) })
		if len(keys) > 0 {
			if err := s.client.Del(ctx, keys...).Err(); err != nil {
				return fmt.Errorf("delete %s: %w", pattern, err)
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

// revokeAccessTokens revokes every tracked access token of userID whose
// session match selects.
func (s *Store) revokeAccessTokens(ctx context.Context, userID uuid.UUID, match func(sessionID string) bool) error {
	pattern := fmt.Sprintf("access:%s:*", userID)
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return fmt.Errorf("scan access tokens: %w", err)
		}
		for _, key := range keys {
			var at AccessToken
			found, err := s.readJSON(ctx, key, &at)
			if err != nil {
				return err
			}
			if !found || !match(at.SessionID) {
				continue
			}
			if err := s.revokeAccessToken(ctx, key, at); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

// revokeAccessToken blocklists one tracked access token for the rest of
// its lifetime and drops its record. A failed blocklist write is returned
// before the record is dropped, so the revoke can be retried instead of
// looking done while the token still works.
func (s *Store) revokeAccessToken(ctx context.Context, key string, at AccessToken) error {
	if ttl := time.Until(at.ExpiresAt); ttl > 0 {
		if err := s.BlockAccessToken(ctx, at.JTI, ttl); err != nil {
			return fmt.Errorf("blocklist access token %s: %w", at.JTI, err)
		}
	}
	if err := s.client.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("drop access token %s: %w", at.JTI, err)
	}
	return nil
}

// readJSON decodes the record at key into v. It reports false when the
// record is gone, for example because it expired.
func (s *Store) readJSON(ctx context.Context, key string, v any) (bool, error) {
	body, err := s.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return false, fmt.Errorf("decode %s: %w", key, err)
	}
	return true, nil
}

// --- Impersonation handoff (one-time cross-origin code) ---
//
// The admin SPA and the account SPA live on different origins, so an
// impersonation token minted for the admin operator cannot be read from
// the account SPA's localStorage. The impersonate endpoints instead
// stash an actor+target grant under a hash of a random code with a short
// TTL; the account SPA exchanges the code (passed via the redirect URL)
// for a freshly-minted session. GETDEL makes the exchange single-use:
// the grant is returned and deleted atomically, so a replayed or shared
// code is dead on second use.

func impersonationHandoffKey(code string) string {
	// Key on the hash, never the raw code, so a Redis dump never reveals
	// a usable code.
	return "imp_handoff:" + HashToken(code)
}

// CreateImpersonationHandoff stores payload under code for ttl. The raw
// code is the capability; only its hash is persisted.
func (s *Store) CreateImpersonationHandoff(ctx context.Context, code string, payload []byte, ttl time.Duration) error {
	if code == "" || ttl <= 0 {
		return fmt.Errorf("redis: impersonation handoff requires a code and positive ttl")
	}
	return s.client.Set(ctx, impersonationHandoffKey(code), payload, ttl).Err()
}

// ConsumeImpersonationHandoff atomically fetches and deletes the grant
// for code (GETDEL), enforcing single use. Returns (nil, nil) when the
// code is unknown, expired, or already consumed.
func (s *Store) ConsumeImpersonationHandoff(ctx context.Context, code string) ([]byte, error) {
	if code == "" {
		return nil, nil
	}
	body, err := s.client.GetDel(ctx, impersonationHandoffKey(code)).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}
