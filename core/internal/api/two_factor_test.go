package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const twoFactorTestKey = "3c5e7a9b1d2f4a6c8e0b2d4f6a8c0e2b4d6f8a0c2e4b6d8f0a2c4e6b8d0f2a4c"

// twoFactorServices opens Postgres and Redis and closes them only after every
// cleanup registered later has run, so seeded users are deleted over a live
// connection. A sealed secret left behind under this test's key would break
// the crypto rotation tests that share the database.
func twoFactorServices(t *testing.T) (*sql.DB, *redis_store.Store) {
	t.Helper()
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		_ = redis.Close()
		_ = db.Close()
	})
	return db, redis
}

func twoFactorRouter(t *testing.T, db *sql.DB, redis *redis_store.Store, encryptionKey string) http.Handler {
	t.Helper()
	cfg := config.Load()
	cfg.EncryptionKey = encryptionKey
	cfg.EncryptionKeyPrevious = ""
	return NewRouter(Deps{DB: db, Redis: redis, Config: cfg})
}

func doJSON(t *testing.T, router http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

type loginResult struct {
	AccessToken    string `json:"access_token"`
	Requires2FA    bool   `json:"requires_2fa"`
	ChallengeToken string `json:"challenge_token"`
}

func login(t *testing.T, router http.Handler, username string) loginResult {
	t.Helper()
	rec := doJSON(t, router, "POST", "/api/auth/login", "", map[string]string{
		"username": username, "password": "testpass123",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data loginResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	return resp.Data
}

// stepCode returns the code for the time step `steps` periods from now. A
// TOTP code is accepted once and never after a newer one, so each check in a
// test uses the next step. Steps 0 and 1 stay inside the accepted window even
// when the clock crosses a step boundary during the test.
func stepCode(t *testing.T, secret string, steps int) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now().Add(time.Duration(steps)*30*time.Second))
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	return code
}

// wrongCode returns a six-digit code that is valid for no step near now.
func wrongCode(t *testing.T, secret string) string {
	t.Helper()
	valid := map[string]bool{}
	for step := -2; step <= 2; step++ {
		valid[stepCode(t, secret, step)] = true
	}
	for _, c := range []string{"000000", "111111", "222222", "333333", "444444", "555555"} {
		if !valid[c] {
			return c
		}
	}
	t.Fatal("no wrong code found")
	return ""
}

// accessToken extracts the access token from a successful verify-2fa response.
func accessToken(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Data.AccessToken == "" {
		t.Fatalf("no access token in %s: %v", rec.Body.String(), err)
	}
	return resp.Data.AccessToken
}

// verifySecondFactor logs in, answers the 2FA challenge with a code derived
// from secret, and returns the response to the verify call.
func verifySecondFactor(t *testing.T, router http.Handler, username, code string) *httptest.ResponseRecorder {
	t.Helper()
	challenge := login(t, router, username)
	if !challenge.Requires2FA || challenge.ChallengeToken == "" {
		t.Fatalf("login did not ask for a second factor: %+v", challenge)
	}
	return doJSON(t, router, "POST", "/api/auth/verify-2fa", "", map[string]string{
		"challenge_token": challenge.ChallengeToken, "code": code,
	})
}

func storedTOTPColumns(t *testing.T, db *sql.DB, id uuid.UUID) (sql.NullString, []byte) {
	t.Helper()
	var legacy sql.NullString
	var sealed []byte
	if err := db.QueryRow(`SELECT totp_secret, totp_secret_enc FROM users WHERE id = $1`, id).
		Scan(&legacy, &sealed); err != nil {
		t.Fatalf("read totp columns: %v", err)
	}
	return legacy, sealed
}

// TestTwoFactor_EnrolmentSealsSecret_Integration walks enrolment and login
// through the real router: the stored secret is ciphertext under
// ENCRYPTION_KEY, it still verifies codes, and the only response that ever
// carries it is the one-time setup payload.
func TestTwoFactor_EnrolmentSealsSecret_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	userID, username := seedUser(t, db, "owner")

	access := login(t, router, username).AccessToken
	if access == "" {
		t.Fatal("login without 2FA returned no access token")
	}

	rec := doJSON(t, router, "POST", "/api/auth/2fa/setup", access, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	var setup struct {
		Data struct {
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setup); err != nil {
		t.Fatalf("decode setup: %v", err)
	}
	secret := setup.Data.Secret
	if secret == "" {
		t.Fatal("setup returned no secret")
	}

	legacy, sealed := storedTOTPColumns(t, db, userID)
	if legacy.Valid {
		t.Fatal("setup wrote the secret to the plaintext column")
	}
	if len(sealed) == 0 || bytes.Contains(sealed, []byte(secret)) {
		t.Fatal("setup did not store the secret as ciphertext")
	}
	plain, err := crypto.Decrypt(sealed, twoFactorTestKey)
	if err != nil || string(plain) != secret {
		t.Fatalf("stored ciphertext does not decrypt to the enrolled secret: %v", err)
	}

	enableCode := stepCode(t, secret, 0)
	rec = doJSON(t, router, "POST", "/api/auth/2fa/enable", access, map[string]string{"code": enableCode})
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("enable response carries the secret")
	}

	for _, path := range []string{"/api/auth/2fa/status", "/api/auth/me"} {
		rec = doJSON(t, router, "GET", path, access, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("GET %s response carries the secret", path)
		}
	}

	// The code that enabled 2FA was accepted once and cannot log in.
	rec = verifySecondFactor(t, router, username, enableCode)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("verify-2fa replaying the enable code: %d, want 401", rec.Code)
	}

	rec = verifySecondFactor(t, router, username, stepCode(t, secret, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("verify-2fa with a valid code: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("verify-2fa response carries the secret")
	}

	rec = verifySecondFactor(t, router, username, wrongCode(t, secret))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("verify-2fa with a wrong code: %d, want 401", rec.Code)
	}
}

// TestTwoFactor_SetupWithoutKeyRefuses_Integration proves a panel with no
// ENCRYPTION_KEY refuses to enrol rather than storing the secret in clear.
func TestTwoFactor_SetupWithoutKeyRefuses_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, "")
	userID, username := seedUser(t, db, "owner")

	access := login(t, router, username).AccessToken
	rec := doJSON(t, router, "POST", "/api/auth/2fa/setup", access, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("setup without a key: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "encryption_not_configured") {
		t.Fatalf("setup without a key: body %s", rec.Body.String())
	}
	legacy, sealed := storedTOTPColumns(t, db, userID)
	if legacy.Valid || len(sealed) != 0 {
		t.Fatal("setup without a key stored a secret")
	}
}

// TestTwoFactor_LegacyPlaintextSecret_Integration covers an install that
// enrolled users before secrets were sealed: login keeps working on the
// plaintext row, and again after the startup sweep sealed it.
func TestTwoFactor_LegacyPlaintextSecret_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	userID, username := seedUser(t, db, "owner")

	const secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	if _, err := db.Exec(`UPDATE users SET totp_secret = $2, totp_enabled = true WHERE id = $1`, userID, secret); err != nil {
		t.Fatalf("seed legacy secret: %v", err)
	}

	legacyCode := stepCode(t, secret, 0)
	rec := verifySecondFactor(t, router, username, legacyCode)
	if rec.Code != http.StatusOK {
		t.Fatalf("verify-2fa on a legacy plaintext secret: %d %s", rec.Code, rec.Body.String())
	}

	keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	if _, err := repo.NewTOTPSecretRepo(db, keyring).SealLegacy(t.Context()); err != nil {
		t.Fatalf("seal legacy: %v", err)
	}
	legacy, sealed := storedTOTPColumns(t, db, userID)
	if legacy.Valid || len(sealed) == 0 {
		t.Fatal("the sweep left the legacy secret unsealed")
	}

	// Sealing keeps the replay record: the code used before is still spent.
	rec = verifySecondFactor(t, router, username, legacyCode)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("verify-2fa replaying a code across sealing: %d, want 401", rec.Code)
	}
	rec = verifySecondFactor(t, router, username, stepCode(t, secret, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("verify-2fa after sealing: %d %s", rec.Code, rec.Body.String())
	}
}

// TestTwoFactor_BackupCodeIsSingleUse_Integration fires the same backup code
// at verify-2fa from several challenges at once. A backup code is single-use,
// so exactly one request may get a session; the rest must be refused and the
// code must be gone afterwards.
func TestTwoFactor_BackupCodeIsSingleUse_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	userID, username := seedUser(t, db, "owner")

	keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	if err := repo.NewTOTPSecretRepo(db, keyring).Set(t.Context(), userID, "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	plainCodes, hashedCodes, err := auth.GenerateBackupCodes()
	if err != nil {
		t.Fatalf("generate backup codes: %v", err)
	}
	if err := repo.NewUserRepo(db).EnableTOTP(t.Context(), userID, hashedCodes); err != nil {
		t.Fatalf("enable totp: %v", err)
	}
	code := plainCodes[3]

	const attempts = 32
	liftTwoFactorLimit(t, attempts)
	challenges := make([]string, attempts)
	for i := range challenges {
		c := login(t, router, username)
		if !c.Requires2FA || c.ChallengeToken == "" {
			t.Fatalf("login %d did not ask for a second factor", i)
		}
		challenges[i] = c.ChallengeToken
	}

	// Keep a connection per request open and idle, so no request waits on a
	// fresh dial while another finishes: the requests reach the database
	// together, the way concurrent logins do on a warm panel.
	db.SetMaxIdleConns(attempts)
	var warm sync.WaitGroup
	for range attempts {
		warm.Add(1)
		go func() {
			defer warm.Done()
			if _, err := db.ExecContext(t.Context(), `SELECT pg_sleep(0.05)`); err != nil {
				t.Errorf("warm connection: %v", err)
			}
		}()
	}
	warm.Wait()

	start := make(chan struct{})
	codes := make(chan int, attempts)
	var wg sync.WaitGroup
	for _, challenge := range challenges {
		wg.Add(1)
		go func(challenge string) {
			defer wg.Done()
			body, err := json.Marshal(map[string]string{"challenge_token": challenge, "code": code})
			if err != nil {
				codes <- -1
				return
			}
			req := httptest.NewRequest("POST", "/api/auth/verify-2fa", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			<-start
			router.ServeHTTP(rec, req)
			codes <- rec.Code
		}(challenge)
	}
	close(start)
	wg.Wait()
	close(codes)

	succeeded, refused := 0, 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			succeeded++
		case http.StatusUnauthorized:
			refused++
		default:
			t.Errorf("verify-2fa answered %d, want 200 or 401", c)
		}
	}
	if succeeded != 1 || refused != attempts-1 {
		t.Fatalf("one backup code opened %d sessions (%d refused), want exactly 1", succeeded, refused)
	}

	user, err := repo.NewUserRepo(db).FindByID(t.Context(), userID)
	if err != nil || user == nil {
		t.Fatalf("reload user: %v", err)
	}
	if auth.VerifyBackupCode(code, user.BackupCodes) >= 0 {
		t.Fatal("the used backup code is still stored")
	}
	if len(user.BackupCodes) != len(hashedCodes)-1 {
		t.Fatalf("%d backup codes left, want %d", len(user.BackupCodes), len(hashedCodes)-1)
	}

	rec := verifySecondFactor(t, router, username, code)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("reusing a consumed backup code: %d, want 401", rec.Code)
	}
}

// enrolTOTPUser seeds an owner with a sealed TOTP secret, 2FA enabled and a
// fresh set of backup codes.
func enrolTOTPUser(t *testing.T, db *sql.DB) (uuid.UUID, string, string) {
	t.Helper()
	userID, username := seedUser(t, db, "owner")
	keyring, err := crypto.NewKeyring(twoFactorTestKey, "")
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	key, err := auth.GenerateTOTPKey(username)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	if err := repo.NewTOTPSecretRepo(db, keyring).Set(t.Context(), userID, key.Secret()); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	_, hashed, err := auth.GenerateBackupCodes()
	if err != nil {
		t.Fatalf("generate backup codes: %v", err)
	}
	if err := repo.NewUserRepo(db).EnableTOTP(t.Context(), userID, hashed); err != nil {
		t.Fatalf("enable totp: %v", err)
	}
	return userID, username, key.Secret()
}

// TestTwoFactor_TOTPCodeIsSingleUseAcrossChecks_Integration: a TOTP code is
// accepted once across every place that checks one (RFC 6238 section 5.2).
// After login accepts it, the same code cannot log in again, regenerate
// backup codes or disable 2FA, and a code for an older step is refused once
// a newer one was accepted.
func TestTwoFactor_TOTPCodeIsSingleUseAcrossChecks_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	userID, username, secret := enrolTOTPUser(t, db)

	code0 := stepCode(t, secret, 0)
	rec := verifySecondFactor(t, router, username, code0)
	if rec.Code != http.StatusOK {
		t.Fatalf("first login: %d %s", rec.Code, rec.Body.String())
	}
	access := accessToken(t, rec)

	if rec := verifySecondFactor(t, router, username, code0); rec.Code != http.StatusUnauthorized {
		t.Fatalf("login replaying the code: %d, want 401", rec.Code)
	}
	if rec := doJSON(t, router, "POST", "/api/auth/2fa/backup-codes", access, map[string]string{"code": code0}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("backup-code regeneration replaying the code: %d, want 401", rec.Code)
	}
	if rec := doJSON(t, router, "POST", "/api/auth/2fa/disable", access, map[string]string{"code": code0}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disable replaying the code: %d, want 401", rec.Code)
	}

	code1 := stepCode(t, secret, 1)
	if rec := doJSON(t, router, "POST", "/api/auth/2fa/backup-codes", access, map[string]string{"code": code1}); rec.Code != http.StatusOK {
		t.Fatalf("backup-code regeneration with a newer code: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, "POST", "/api/auth/2fa/disable", access, map[string]string{"code": code1}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disable replaying the regeneration code: %d, want 401", rec.Code)
	}
	if rec := verifySecondFactor(t, router, username, code0); rec.Code != http.StatusUnauthorized {
		t.Fatalf("login with an older step after a newer one: %d, want 401", rec.Code)
	}

	user, err := repo.NewUserRepo(db).FindByID(t.Context(), userID)
	if err != nil || user == nil || !user.TOTPEnabled {
		t.Fatalf("2FA was disabled by a replayed code: user=%v err=%v", user, err)
	}
}

// TestTwoFactor_TOTPCodeIsSingleUseUnderConcurrency_Integration fires one TOTP
// code at verify-2fa from many challenges at once: exactly one gets a session.
func TestTwoFactor_TOTPCodeIsSingleUseUnderConcurrency_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	_, username, secret := enrolTOTPUser(t, db)

	const attempts = 32
	liftTwoFactorLimit(t, attempts)
	challenges := make([]string, attempts)
	for i := range challenges {
		c := login(t, router, username)
		if !c.Requires2FA || c.ChallengeToken == "" {
			t.Fatalf("login %d did not ask for a second factor", i)
		}
		challenges[i] = c.ChallengeToken
	}
	code := stepCode(t, secret, 1)

	db.SetMaxIdleConns(attempts)
	var warm sync.WaitGroup
	for range attempts {
		warm.Add(1)
		go func() {
			defer warm.Done()
			if _, err := db.ExecContext(t.Context(), `SELECT pg_sleep(0.05)`); err != nil {
				t.Errorf("warm connection: %v", err)
			}
		}()
	}
	warm.Wait()

	start := make(chan struct{})
	codes := make(chan int, attempts)
	var wg sync.WaitGroup
	for _, challenge := range challenges {
		wg.Add(1)
		go func(challenge string) {
			defer wg.Done()
			body, err := json.Marshal(map[string]string{"challenge_token": challenge, "code": code})
			if err != nil {
				codes <- -1
				return
			}
			req := httptest.NewRequest("POST", "/api/auth/verify-2fa", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			<-start
			router.ServeHTTP(rec, req)
			codes <- rec.Code
		}(challenge)
	}
	close(start)
	wg.Wait()
	close(codes)

	succeeded, refused := 0, 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			succeeded++
		case http.StatusUnauthorized:
			refused++
		default:
			t.Errorf("verify-2fa answered %d, want 200 or 401", c)
		}
	}
	if succeeded != 1 || refused != attempts-1 {
		t.Fatalf("one TOTP code opened %d sessions (%d refused), want exactly 1", succeeded, refused)
	}
}

// A correct password resets the per-IP login counter, so the second factor
// needs its own limit: after five wrong codes even the right one is refused,
// from the same challenge or a fresh one.
func TestTwoFactor_VerifyLocksAfterWrongCodes_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	_, username, secret := enrolTOTPUser(t, db)

	challenge := login(t, router, username).ChallengeToken
	verify := func(challenge, code string) *httptest.ResponseRecorder {
		return doJSON(t, router, "POST", "/api/auth/verify-2fa", "", map[string]string{
			"challenge_token": challenge, "code": code,
		})
	}
	wrong := wrongCode(t, secret)
	for i := range twoFactorMaxAttempts {
		if rec := verify(challenge, wrong); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d %s, want 401", i+1, rec.Code, rec.Body.String())
		}
	}
	if rec := verify(challenge, stepCode(t, secret, 0)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right code after the limit: %d %s, want 429", rec.Code, rec.Body.String())
	}
	fresh := login(t, router, username).ChallengeToken
	if rec := verify(fresh, stepCode(t, secret, 0)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right code on a fresh challenge after the limit: %d %s, want 429", rec.Code, rec.Body.String())
	}
}

// A correct code clears the budget, so a user who mistyped is not locked out
// of the next check.
func TestTwoFactor_CorrectCodeClearsAttempts_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	_, username, secret := enrolTOTPUser(t, db)

	challenge := login(t, router, username).ChallengeToken
	wrong := wrongCode(t, secret)
	for range twoFactorMaxAttempts - 1 {
		doJSON(t, router, "POST", "/api/auth/verify-2fa", "", map[string]string{"challenge_token": challenge, "code": wrong})
	}
	rec := doJSON(t, router, "POST", "/api/auth/verify-2fa", "", map[string]string{
		"challenge_token": challenge, "code": stepCode(t, secret, 0),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("right code inside the limit: %d %s", rec.Code, rec.Body.String())
	}
	access := accessToken(t, rec)
	for i := range twoFactorMaxAttempts {
		if rec := doJSON(t, router, "POST", "/api/auth/2fa/backup-codes", access, map[string]string{"code": wrong}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d after a success: %d, want 401", i+1, rec.Code)
		}
	}
}

// Disabling 2FA takes a code too. An attacker holding an access token must
// not be able to guess one.
func TestTwoFactor_DisableLocksAfterWrongCodes_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := twoFactorServices(t)
	router := twoFactorRouter(t, db, redis, twoFactorTestKey)
	userID, username, secret := enrolTOTPUser(t, db)

	rec := verifySecondFactor(t, router, username, stepCode(t, secret, 0))
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	access := accessToken(t, rec)
	wrong := wrongCode(t, secret)
	for i := range twoFactorMaxAttempts {
		if rec := doJSON(t, router, "POST", "/api/auth/2fa/disable", access, map[string]string{"code": wrong}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d %s, want 401", i+1, rec.Code, rec.Body.String())
		}
	}
	if rec := doJSON(t, router, "POST", "/api/auth/2fa/disable", access, map[string]string{"code": stepCode(t, secret, 1)}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right code after the limit: %d %s, want 429", rec.Code, rec.Body.String())
	}
	user, err := repo.NewUserRepo(db).FindByID(t.Context(), userID)
	if err != nil || user == nil || !user.TOTPEnabled {
		t.Fatalf("2FA was disabled past the attempt limit: user=%v err=%v", user, err)
	}
}

// liftTwoFactorLimit lets a race test send n concurrent checks for one user
// to the database instead of having all but five refused by the limiter.
func liftTwoFactorLimit(t *testing.T, n int) {
	t.Helper()
	saved := twoFactorMaxAttempts
	twoFactorMaxAttempts = n
	t.Cleanup(func() { twoFactorMaxAttempts = saved })
}
