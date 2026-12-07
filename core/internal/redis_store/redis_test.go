package redis_store_test

import (
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

func TestCredentialAttemptsAreAtomicAndExpire(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	const concurrent = 12
	counts := make(chan int64, concurrent)
	errs := make(chan error, concurrent)
	var pending sync.WaitGroup
	for range concurrent {
		pending.Go(func() {
			count, err := store.RecordCredentialAttempt(t.Context(), userID, time.Minute)
			counts <- count
			errs <- err
		})
	}
	pending.Wait()
	close(counts)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	got := make([]int64, 0, concurrent)
	for count := range counts {
		got = append(got, count)
	}
	slices.Sort(got)
	for i, count := range got {
		require.EqualValues(t, i+1, count, "each concurrent attempt must reserve a distinct slot")
	}

	otherID := uuid.New()
	count, err := store.RecordCredentialAttempt(t.Context(), otherID, time.Second)
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "another user's budget is independent")
	require.Eventually(t, func() bool {
		count, err := store.RecordCredentialAttempt(t.Context(), otherID, time.Second)
		return assert.NoError(t, err) && count == 1
	}, 3*time.Second, 20*time.Millisecond, "continued attempts must not extend the window")
}

// The mutation budget is a fixed window. A sliding one never reopens for a
// caller that keeps retrying, so an upload that hit the cap stalled for good.
func TestAdminMutationWindowDoesNotSlide(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	count, err := store.RecordAdminMutation(t.Context(), userID, time.Second)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.Eventually(t, func() bool {
		count, err := store.RecordAdminMutation(t.Context(), userID, time.Second)
		return assert.NoError(t, err) && count == 1
	}, 3*time.Second, 20*time.Millisecond, "continued mutations must not extend the window")
}

func openTestRedis(t *testing.T) *redis_store.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	url := os.Getenv("REDIS_URL")
	if url == "" {
		url = "redis://localhost:6379/0"
	}
	store, err := redis_store.Connect(url)
	if err != nil {
		t.Skipf("skipping: redis not available: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestImpersonationHandoffRoundTrip(t *testing.T) {
	store := openTestRedis(t)
	code := "code-" + redis_store.HashToken(t.Name())
	payload := []byte(`{"actor_id":"a","target_id":"b"}`)

	require.NoError(t, store.CreateImpersonationHandoff(t.Context(), code, payload, time.Minute))

	got, err := store.ConsumeImpersonationHandoff(t.Context(), code)
	require.NoError(t, err)
	assert.Equal(t, payload, got)
}

func TestImpersonationHandoffSingleUse(t *testing.T) {
	store := openTestRedis(t)
	code := "code-" + redis_store.HashToken(t.Name())
	require.NoError(t, store.CreateImpersonationHandoff(t.Context(), code, []byte("x"), time.Minute))

	first, err := store.ConsumeImpersonationHandoff(t.Context(), code)
	require.NoError(t, err)
	require.Equal(t, []byte("x"), first)

	// Second consume must return nothing — GETDEL burned the key.
	second, err := store.ConsumeImpersonationHandoff(t.Context(), code)
	require.NoError(t, err)
	assert.Nil(t, second)
}

func TestImpersonationHandoffUnknownCode(t *testing.T) {
	store := openTestRedis(t)
	got, err := store.ConsumeImpersonationHandoff(t.Context(), "code-"+redis_store.HashToken(t.Name()))
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestImpersonationHandoffExpires(t *testing.T) {
	store := openTestRedis(t)
	code := "code-" + redis_store.HashToken(t.Name())
	require.NoError(t, store.CreateImpersonationHandoff(t.Context(), code, []byte("x"), 50*time.Millisecond))

	time.Sleep(120 * time.Millisecond)
	got, err := store.ConsumeImpersonationHandoff(t.Context(), code)
	require.NoError(t, err)
	assert.Nil(t, got, "an expired handoff code must not be consumable")
}

type testSession struct {
	id, jti, refresh string
}

func testAccess(jti string, ttl time.Duration) redis_store.AccessToken {
	return redis_store.AccessToken{JTI: jti, ExpiresAt: time.Now().Add(ttl)}
}

// startTestSessionWithAccessTTL signs userID in the way the login handler
// does, with an access token that lives for accessTTL.
func startTestSessionWithAccessTTL(t *testing.T, store *redis_store.Store, userID uuid.UUID, accessTTL time.Duration) testSession {
	t.Helper()
	s := testSession{id: uuid.NewString(), jti: uuid.NewString(), refresh: redis_store.HashToken(uuid.NewString())}
	now := time.Now()
	sess := redis_store.Session{ID: s.id, IP: "192.0.2.10", UserAgent: "laptop", CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour)}
	require.NoError(t, store.StartSession(t.Context(), userID, sess, testAccess(s.jti, accessTTL), s.refresh))
	return s
}

func startTestSession(t *testing.T, store *redis_store.Store, userID uuid.UUID) testSession {
	t.Helper()
	return startTestSessionWithAccessTTL(t, store, userID, 10*time.Minute)
}

// rotateTestSession refreshes s the way the refresh handler does, from
// 198.51.100.7. It reports whether the store still accepted s's refresh
// token.
func rotateTestSession(t *testing.T, store *redis_store.Store, userID uuid.UUID, s testSession) (testSession, bool) {
	t.Helper()
	next := testSession{id: s.id, jti: uuid.NewString(), refresh: redis_store.HashToken(uuid.NewString())}
	now := time.Now()
	sess := redis_store.Session{ID: s.id, IP: "198.51.100.7", UserAgent: "phone", LastSeenAt: now, ExpiresAt: now.Add(time.Hour)}
	rotation, err := store.RotateSession(t.Context(), userID, sess, testAccess(next.jti, 10*time.Minute), s.refresh, next.refresh)
	require.NoError(t, err)
	return next, rotation == redis_store.Rotated
}

// bindTestAppToken records an app launch token for session s, the way the
// app launch handler does.
func bindTestAppToken(t *testing.T, store *redis_store.Store, userID uuid.UUID, s testSession) string {
	t.Helper()
	jti := uuid.NewString()
	bound, err := store.BindAccessToken(t.Context(), userID, s.id, testAccess(jti, 10*time.Minute))
	require.NoError(t, err)
	require.True(t, bound, "session %s must accept an app token", s.id)
	return jti
}

func requireBlocked(t *testing.T, store *redis_store.Store, userID uuid.UUID, want bool, jtis ...string) {
	t.Helper()
	for _, jti := range jtis {
		blocked, err := store.IsAccessTokenBlocked(t.Context(), userID, jti)
		require.NoError(t, err)
		require.Equal(t, want, blocked, "access token %s blocklisted", jti)
	}
}

func listedSessions(t *testing.T, store *redis_store.Store, userID uuid.UUID) map[string]redis_store.Session {
	t.Helper()
	sessions, err := store.ListSessions(t.Context(), userID)
	require.NoError(t, err)
	byID := make(map[string]redis_store.Session, len(sessions))
	for _, s := range sessions {
		byID[s.ID] = s
	}
	require.Len(t, byID, len(sessions), "each session is listed once")
	return byID
}

func listedIDs(t *testing.T, store *redis_store.Store, userID uuid.UUID) []string {
	t.Helper()
	ids := []string{}
	for id := range listedSessions(t, store, userID) {
		ids = append(ids, id)
	}
	return ids
}

func requireSessionOf(t *testing.T, store *redis_store.Store, userID uuid.UUID, jti, want string) {
	t.Helper()
	got, err := store.SessionOf(t.Context(), userID, jti)
	require.NoError(t, err)
	require.Equal(t, want, got, "session of access token %s", jti)
}

// Ending a session from the sessions page or by logout must end it: its
// refresh token stops working and every access token it issued is
// refused, also those from before a refresh. Other sessions keep working.
func TestEndSessionEndsItsRefreshChain(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	laptop := startTestSession(t, store, userID)
	first := startTestSession(t, store, userID)
	phone, ok := rotateTestSession(t, store, userID, first)
	require.True(t, ok)
	requireSessionOf(t, store, userID, first.jti, phone.id)
	requireSessionOf(t, store, userID, phone.jti, phone.id)

	require.NoError(t, store.EndSession(t.Context(), userID, phone.id))

	requireBlocked(t, store, userID, true, first.jti, phone.jti)
	_, ok = rotateTestSession(t, store, userID, phone)
	require.False(t, ok, "an ended session must not refresh")
	require.ElementsMatch(t, []string{laptop.id}, listedIDs(t, store, userID))
	requireBlocked(t, store, userID, false, laptop.jti)
	_, ok = rotateTestSession(t, store, userID, laptop)
	require.True(t, ok, "another session must keep refreshing")
}

// The sessions page lists every session that can still refresh, one row
// each, even when none of its access tokens is live any more. A refresh
// updates the last activity and keeps the sign-in time.
func TestSessionListedWhileItCanRefresh(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	idle := startTestSessionWithAccessTTL(t, store, userID, 50*time.Millisecond)
	signedIn := listedSessions(t, store, userID)[idle.id]

	require.Eventually(t, func() bool {
		sid, err := store.SessionOf(t.Context(), userID, idle.jti)
		return assert.NoError(t, err) && sid == ""
	}, 2*time.Second, 20*time.Millisecond, "the access token record must expire with the token")
	require.ElementsMatch(t, []string{idle.id}, listedIDs(t, store, userID),
		"an idle session that can still refresh must stay listed")

	rotated, ok := rotateTestSession(t, store, userID, idle)
	require.True(t, ok)
	_, ok = rotateTestSession(t, store, userID, rotated)
	require.True(t, ok)
	got := listedSessions(t, store, userID)
	require.Len(t, got, 1, "refreshes keep one row per session")
	row := got[idle.id]
	require.Equal(t, "198.51.100.7", row.IP)
	require.Equal(t, "phone", row.UserAgent)
	require.True(t, row.LastSeenAt.After(signedIn.LastSeenAt), "a refresh must update the last activity")
	require.True(t, row.CreatedAt.Equal(signedIn.CreatedAt), "a refresh must keep the sign-in time")

	require.NoError(t, store.EndSession(t.Context(), userID, idle.id))
	require.Empty(t, listedIDs(t, store, userID))
}

// A refresh token is single-use: when the same token is presented twice
// at once, exactly one rotation wins and the session does not fork. The
// losers present a token that was already swapped, which is reuse, so the
// session ends.
func TestRotateSessionIsSingleUse(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	s := startTestSession(t, store, userID)
	const concurrent = 12
	type result struct {
		rotation redis_store.Rotation
		jti      string
	}
	results := make(chan result, concurrent)
	var pending sync.WaitGroup
	for range concurrent {
		pending.Go(func() {
			now := time.Now()
			sess := redis_store.Session{ID: s.id, LastSeenAt: now, ExpiresAt: now.Add(time.Hour)}
			jti := uuid.NewString()
			rotation, err := store.RotateSession(t.Context(), userID, sess, testAccess(jti, time.Minute),
				s.refresh, redis_store.HashToken(uuid.NewString()))
			assert.NoError(t, err)
			results <- result{rotation, jti}
		})
	}
	pending.Wait()
	close(results)
	var winners, reused []string
	for r := range results {
		switch r.rotation {
		case redis_store.Rotated:
			winners = append(winners, r.jti)
		case redis_store.RotationReused:
			reused = append(reused, r.jti)
		}
	}
	require.Len(t, winners, 1, "exactly one rotation of a refresh token may succeed")
	require.NotEmpty(t, reused, "presenting the swapped token again is reuse")
	requireBlocked(t, store, userID, true, s.jti, winners[0])
	require.Empty(t, listedIDs(t, store, userID), "reuse must end the session")
}

// Presenting a refresh token after it was rotated is reuse: someone holds
// a copy. The session ends, also for the holder of the newer token.
func TestRotateSessionReuseEndsTheSession(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	laptop := startTestSession(t, store, userID)
	stolen := startTestSession(t, store, userID)
	current, ok := rotateTestSession(t, store, userID, stolen)
	require.True(t, ok)

	now := time.Now()
	replayed := redis_store.Session{ID: stolen.id, LastSeenAt: now, ExpiresAt: now.Add(time.Hour)}
	replayJTI := uuid.NewString()
	rotation, err := store.RotateSession(t.Context(), userID, replayed, testAccess(replayJTI, time.Minute),
		stolen.refresh, redis_store.HashToken(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, redis_store.RotationReused, rotation)

	requireBlocked(t, store, userID, true, stolen.jti, current.jti)
	requireSessionOf(t, store, userID, replayJTI, "")
	_, ok = rotateTestSession(t, store, userID, current)
	require.False(t, ok, "the newer refresh token must die with its session")
	require.ElementsMatch(t, []string{laptop.id}, listedIDs(t, store, userID))
	requireBlocked(t, store, userID, false, laptop.jti)

	rotation, err = store.RotateSession(t.Context(), userID, replayed, testAccess(uuid.NewString(), time.Minute),
		stolen.refresh, redis_store.HashToken(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, redis_store.RotationRefused, rotation, "a token of an ended session is refused")
}

// A panel token handed to an app on launch belongs to the session that
// launched the app: ending the session revokes it, and an ended session
// cannot hand out new ones.
func TestBindAccessTokenEndsWithItsSession(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	s := startTestSession(t, store, userID)
	appJTI := bindTestAppToken(t, store, userID, s)
	requireSessionOf(t, store, userID, appJTI, s.id)

	require.NoError(t, store.EndSession(t.Context(), userID, s.id))

	requireBlocked(t, store, userID, true, s.jti, appJTI)
	late := uuid.NewString()
	bound, err := store.BindAccessToken(t.Context(), userID, s.id, testAccess(late, 10*time.Minute))
	require.NoError(t, err)
	require.False(t, bound, "an ended session must not hand out app tokens")
	requireSessionOf(t, store, userID, late, "")
}

// A password change ends every session the user holds: each tracked
// access token is blocklisted, the list is empty, and every refresh
// token stops working. Another user's sessions are left alone.
func TestRevokeAllSessions(t *testing.T) {
	store := openTestRedis(t)
	ctx := t.Context()
	userID, otherID := uuid.New(), uuid.New()

	sessions := []testSession{startTestSession(t, store, userID), startTestSession(t, store, userID)}
	appJTI := bindTestAppToken(t, store, userID, sessions[0])
	other := startTestSession(t, store, otherID)

	require.NoError(t, store.RevokeAllSessions(ctx, userID))

	requireBlocked(t, store, userID, true, appJTI)

	for _, s := range sessions {
		requireBlocked(t, store, userID, true, s.jti)
		_, ok := rotateTestSession(t, store, userID, s)
		assert.False(t, ok, "refresh token of session %s must stop working", s.id)
	}
	assert.Empty(t, listedIDs(t, store, userID))

	requireBlocked(t, store, otherID, false, other.jti)
	assert.ElementsMatch(t, []string{other.id}, listedIDs(t, store, otherID))
	_, ok := rotateTestSession(t, store, otherID, other)
	assert.True(t, ok, "another user's refresh token must survive")
}

// An email change ends every other session but keeps the one that made
// the change, including its access tokens from before a refresh.
func TestRevokeOtherSessions(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	earlier := startTestSession(t, store, userID)
	current, ok := rotateTestSession(t, store, userID, earlier)
	require.True(t, ok)
	phoneFirst := startTestSession(t, store, userID)
	phone, ok := rotateTestSession(t, store, userID, phoneFirst)
	require.True(t, ok)
	tablet := startTestSession(t, store, userID)
	currentApp := bindTestAppToken(t, store, userID, current)
	phoneApp := bindTestAppToken(t, store, userID, phone)

	require.NoError(t, store.RevokeOtherSessions(t.Context(), userID, current.jti))

	requireBlocked(t, store, userID, true, phoneFirst.jti, phone.jti, tablet.jti, phoneApp)
	requireBlocked(t, store, userID, false, currentApp)
	for _, s := range []testSession{phone, tablet} {
		_, ok := rotateTestSession(t, store, userID, s)
		require.False(t, ok, "session %s must not refresh after it was ended", s.id)
	}
	requireBlocked(t, store, userID, false, earlier.jti, current.jti)
	require.ElementsMatch(t, []string{current.id}, listedIDs(t, store, userID))
	_, ok = rotateTestSession(t, store, userID, current)
	require.True(t, ok, "the session that made the change must keep refreshing")
}

func TestRevokeOtherSessionsRequiresKnownCurrentSession(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	s := startTestSession(t, store, userID)

	require.Error(t, store.RevokeOtherSessions(t.Context(), userID, uuid.NewString()))
	require.ElementsMatch(t, []string{s.id}, listedIDs(t, store, userID))
	_, ok := rotateTestSession(t, store, userID, s)
	require.True(t, ok, "an unknown current session must not delete other sessions")
}
