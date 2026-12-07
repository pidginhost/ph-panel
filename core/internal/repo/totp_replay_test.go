package repo_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// stepCode returns the code for the time step `steps` periods from now. The
// tests only use the current and the next step, which stay inside the
// accepted window even if the clock crosses a step boundary mid-test.
func stepCode(t *testing.T, secret string, steps int) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now().Add(time.Duration(steps)*30*time.Second))
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	return code
}

// wrongCode returns a six-digit code that is not valid for any step in the
// accepted window.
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

func verify(t *testing.T, store *repo.TOTPSecretRepo, id uuid.UUID, code string, enabled bool) bool {
	t.Helper()
	ok, err := store.VerifyCode(t.Context(), id, code, enabled)
	if err != nil {
		t.Fatalf("verify code: %v", err)
	}
	return ok
}

// A TOTP code is accepted once. Its time step, and every older step, is
// refused afterwards, so a code seen by an observer or phished from the user
// cannot open a second session inside its validity window.
func TestTOTPSecretRepo_VerifyCodeRefusesReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	secret := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, secret); err != nil {
		t.Fatalf("set: %v", err)
	}

	current := stepCode(t, secret, 0)
	if !verify(t, store, id, current, false) {
		t.Fatal("a fresh code for the current step was refused")
	}
	if verify(t, store, id, current, false) {
		t.Fatal("the same code was accepted twice")
	}
	next := stepCode(t, secret, 1)
	if next != current && !verify(t, store, id, next, false) {
		t.Fatal("a code for a newer step was refused")
	}
	if verify(t, store, id, next, false) {
		t.Fatal("the newer code was accepted twice")
	}
	if verify(t, store, id, current, false) {
		t.Fatal("a code for an older step was accepted after a newer one")
	}
	if verify(t, store, id, wrongCode(t, secret), false) {
		t.Fatal("a wrong code was accepted")
	}
}

func TestTOTPSecretRepo_VerifyCodeIsAtomic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	secret := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, secret); err != nil {
		t.Fatalf("set: %v", err)
	}
	code := stepCode(t, secret, 0)

	const attempts = 24
	db.SetMaxIdleConns(attempts)
	start := make(chan struct{})
	results := make(chan bool, attempts)
	var wg sync.WaitGroup
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := store.VerifyCode(t.Context(), id, code, false)
			if err != nil {
				t.Errorf("verify code: %v", err)
			}
			results <- ok
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	accepted := 0
	for ok := range results {
		if ok {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("one TOTP code was accepted %d times, want exactly 1", accepted)
	}
}

// Enrolling a new secret, or disabling 2FA, starts the replay record over:
// the record belongs to the secret, not the user.
func TestTOTPSecretRepo_NewSecretResetsReplayRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id := seedTOTPUser(t, db, "", false)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	first := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, first); err != nil {
		t.Fatalf("set: %v", err)
	}
	if !verify(t, store, id, stepCode(t, first, 1), false) {
		t.Fatal("first secret: code refused")
	}

	second := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, second); err != nil {
		t.Fatalf("set second: %v", err)
	}
	if !verify(t, store, id, stepCode(t, second, 0), false) {
		t.Fatal("a new secret inherited the old secret's replay record")
	}

	users := repo.NewUserRepo(db)
	if err := users.DisableTOTP(t.Context(), id); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := store.VerifyCode(t.Context(), id, stepCode(t, second, 0), false); !errors.Is(err, repo.ErrNoTOTPSecret) {
		t.Fatalf("verify after disable: %v, want ErrNoTOTPSecret", err)
	}
	third := newTOTPSecret(t)
	if err := store.Set(t.Context(), id, third); err != nil {
		t.Fatalf("set third: %v", err)
	}
	if !verify(t, store, id, stepCode(t, third, 0), false) {
		t.Fatal("re-enrolling after disable kept the old replay record")
	}
}

// A legacy plaintext secret gets the same protection before the startup
// sweep seals it.
func TestTOTPSecretRepo_VerifyCodeRefusesReplayOnLegacySecret(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	secret := newTOTPSecret(t)
	id := seedTOTPUser(t, db, secret, true)
	defer deleteTOTPUser(db, id)

	store := repo.NewTOTPSecretRepo(db, totpTestKeyring(t, totpTestKey))
	code := stepCode(t, secret, 0)
	if !verify(t, store, id, code, true) {
		t.Fatal("legacy secret: fresh code refused")
	}
	if verify(t, store, id, code, true) {
		t.Fatal("legacy secret: code accepted twice")
	}
}
