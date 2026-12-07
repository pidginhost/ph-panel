package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type fakeProfileStore struct {
	user      *models.User
	findErr   error
	updated   bool
	updateErr error
	writes    []repo.OwnProfileChange
}

func (f *fakeProfileStore) FindByID(context.Context, uuid.UUID) (*models.User, error) {
	if f.user == nil {
		return nil, f.findErr
	}
	u := *f.user
	return &u, f.findErr
}

func (f *fakeProfileStore) UpdateOwnProfile(_ context.Context, _ uuid.UUID, c repo.OwnProfileChange) (bool, error) {
	f.writes = append(f.writes, c)
	return f.updated, f.updateErr
}

type fakeRevoker struct {
	err        error
	revoked    []uuid.UUID
	othersErr  error
	keptJTIs   []string
	attemptErr error
	attempts   int64
	// store, when set, records whether a profile write happened before
	// other sessions were ended.
	store            *fakeProfileStore
	writesBeforeKeep int
}

func (f *fakeRevoker) RecordCredentialAttempt(context.Context, uuid.UUID, time.Duration) (int64, error) {
	f.attempts++
	return f.attempts, f.attemptErr
}

func (f *fakeRevoker) RevokeAllSessions(_ context.Context, userID uuid.UUID) error {
	f.revoked = append(f.revoked, userID)
	return f.err
}

func (f *fakeRevoker) RevokeOtherSessions(_ context.Context, _ uuid.UUID, keepJTI string) error {
	f.keptJTIs = append(f.keptJTIs, keepJTI)
	if f.store != nil {
		f.writesBeforeKeep = len(f.store.writes)
	}
	return f.othersErr
}

type fakeAudit struct{ entries []any }

func (f *fakeAudit) Log(_ *http.Request, _, _, _ string, details any) {
	f.entries = append(f.entries, details)
}

const (
	profileTestPassword = "current-pass"
	profileTestJTI      = "current-session-jti"
)

func profileTestUser(t *testing.T) *models.User {
	t.Helper()
	hash, err := auth.HashPassword(profileTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	return &models.User{
		ID: uuid.New(), Email: "old@example.test", DisplayName: "Old",
		PasswordHash: hash, Role: models.RoleAccount, Status: models.StatusActive,
	}
}

func serveOwnProfile(t *testing.T, u *OwnProfileUpdater, userID uuid.UUID, body map[string]string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/profile", bytes.NewReader(raw))
	ctx := context.WithValue(req.Context(), mw.CtxUserID, userID)
	req = req.WithContext(context.WithValue(ctx, mw.CtxJTI, profileTestJTI))
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, req)
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec.Code, resp.Error
}

func TestOwnProfilePasswordChangeRevokesSessionsOfTheUser(t *testing.T) {
	user := profileTestUser(t)
	store := &fakeProfileStore{user: user, updated: true}
	revoker := &fakeRevoker{}
	u := &OwnProfileUpdater{users: store, sessions: revoker, audit: &fakeAudit{}}

	code, errCode := serveOwnProfile(t, u, user.ID, map[string]string{"password": "next-pass", "current_password": profileTestPassword})

	if code != http.StatusOK {
		t.Fatalf("status %d error %q, want 200", code, errCode)
	}
	if len(store.writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(store.writes))
	}
	w := store.writes[0]
	if w.ExpectPasswordHash != user.PasswordHash {
		t.Fatal("write is not conditional on the verified password hash")
	}
	if !auth.CheckPassword(w.PasswordHash, "next-pass") {
		t.Fatal("stored hash does not verify the new password")
	}
	if len(revoker.revoked) != 1 || revoker.revoked[0] != user.ID {
		t.Fatalf("revoked = %v, want [%v]", revoker.revoked, user.ID)
	}
}

// An email change ends every other session the user holds and keeps the
// one that made it. The others end before the write, so an email change
// that could not end them is refused and writes nothing.
func TestOwnProfileEmailChangeEndsOtherSessions(t *testing.T) {
	user := profileTestUser(t)
	store := &fakeProfileStore{user: user, updated: true}
	revoker := &fakeRevoker{store: store}
	u := &OwnProfileUpdater{users: store, sessions: revoker, audit: &fakeAudit{}}

	code, errCode := serveOwnProfile(t, u, user.ID, map[string]string{"email": "new@example.test", "current_password": profileTestPassword})

	if code != http.StatusOK {
		t.Fatalf("status %d error %q, want 200", code, errCode)
	}
	if len(store.writes) != 1 || store.writes[0].Email != "new@example.test" {
		t.Fatalf("writes = %+v, want one email write", store.writes)
	}
	if len(revoker.keptJTIs) != 1 || revoker.keptJTIs[0] != profileTestJTI {
		t.Fatalf("other sessions ended keeping %v, want [%s]", revoker.keptJTIs, profileTestJTI)
	}
	if revoker.writesBeforeKeep != 0 {
		t.Fatal("other sessions must end before the email is written")
	}
	if len(revoker.revoked) != 0 {
		t.Fatalf("an email change must keep the current session; all sessions revoked for %v", revoker.revoked)
	}

	t.Run("together with a password change every session ends", func(t *testing.T) {
		store := &fakeProfileStore{user: user, updated: true}
		revoker := &fakeRevoker{}
		u := &OwnProfileUpdater{users: store, sessions: revoker, audit: &fakeAudit{}}
		code, errCode := serveOwnProfile(t, u, user.ID, map[string]string{
			"email": "new@example.test", "password": "next-pass", "current_password": profileTestPassword,
		})
		if code != http.StatusOK {
			t.Fatalf("status %d error %q, want 200", code, errCode)
		}
		if len(revoker.revoked) != 1 {
			t.Fatalf("revoked = %v, want every session of %v", revoker.revoked, user.ID)
		}
	})

	t.Run("display name alone ends no session", func(t *testing.T) {
		store := &fakeProfileStore{user: user, updated: true}
		revoker := &fakeRevoker{}
		u := &OwnProfileUpdater{users: store, sessions: revoker, audit: &fakeAudit{}}
		code, errCode := serveOwnProfile(t, u, user.ID, map[string]string{"display_name": "New", "email": user.Email})
		if code != http.StatusOK {
			t.Fatalf("status %d error %q, want 200", code, errCode)
		}
		if len(revoker.keptJTIs) != 0 || len(revoker.revoked) != 0 {
			t.Fatalf("sessions ended: others %v all %v, want none", revoker.keptJTIs, revoker.revoked)
		}
	})
}

func TestOwnProfileRefusesChangesItCannotComplete(t *testing.T) {
	tests := []struct {
		name       string
		store      func(*models.User) *fakeProfileStore
		revoker    *fakeRevoker
		body       map[string]string
		wantCode   int
		wantErr    string
		wantWrites int
		wantRevoke int
	}{
		{
			name:     "wrong current password writes nothing",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  &fakeRevoker{},
			body:     map[string]string{"display_name": "New", "password": "next-pass", "current_password": "guess"},
			wantCode: http.StatusForbidden, wantErr: "invalid_current_password",
		},
		{
			name:     "password change without a session store",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  nil,
			body:     map[string]string{"password": "next-pass", "current_password": profileTestPassword},
			wantCode: http.StatusServiceUnavailable, wantErr: "credential_check_unavailable",
		},
		{
			name:     "password check limit unavailable",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  &fakeRevoker{attemptErr: errors.New("redis unavailable")},
			body:     map[string]string{"email": "new@example.test", "current_password": profileTestPassword},
			wantCode: http.StatusServiceUnavailable, wantErr: "credential_check_unavailable",
		},
		{
			name:     "password check limit exhausted",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  &fakeRevoker{attempts: 5},
			body:     map[string]string{"email": "new@example.test", "current_password": profileTestPassword},
			wantCode: http.StatusTooManyRequests, wantErr: "credential_check_limited",
		},
		{
			name:     "password changed concurrently after the check",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: false} },
			revoker:  &fakeRevoker{},
			body:     map[string]string{"password": "next-pass", "current_password": profileTestPassword},
			wantCode: http.StatusForbidden, wantErr: "invalid_current_password", wantWrites: 1,
		},
		{
			name: "store write fails",
			store: func(u *models.User) *fakeProfileStore {
				return &fakeProfileStore{user: u, updateErr: errors.New("connection reset")}
			},
			revoker:  &fakeRevoker{},
			body:     map[string]string{"password": "next-pass", "current_password": profileTestPassword},
			wantCode: http.StatusInternalServerError, wantErr: "profile_update_failed", wantWrites: 1,
		},
		{
			name:     "Redis cleanup failure does not undo durable invalidation",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  &fakeRevoker{err: errors.New("redis: connection refused")},
			body:     map[string]string{"password": "next-pass", "current_password": profileTestPassword},
			wantCode: http.StatusOK, wantWrites: 1, wantRevoke: 1,
		},
		{
			name:     "other sessions cannot be ended",
			store:    func(u *models.User) *fakeProfileStore { return &fakeProfileStore{user: u, updated: true} },
			revoker:  &fakeRevoker{othersErr: errors.New("redis: connection refused")},
			body:     map[string]string{"email": "new@example.test", "current_password": profileTestPassword},
			wantCode: http.StatusServiceUnavailable, wantErr: "session_revoke_failed",
		},
		{
			name: "user lookup fails",
			store: func(*models.User) *fakeProfileStore {
				return &fakeProfileStore{findErr: errors.New("connection reset")}
			},
			revoker:  &fakeRevoker{},
			body:     map[string]string{"display_name": "New"},
			wantCode: http.StatusInternalServerError, wantErr: "user_lookup_failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			user := profileTestUser(t)
			store := tt.store(user)
			u := &OwnProfileUpdater{users: store, audit: &fakeAudit{}}
			if tt.revoker != nil {
				u.sessions = tt.revoker
			}

			code, errCode := serveOwnProfile(t, u, user.ID, tt.body)

			if code != tt.wantCode || errCode != tt.wantErr {
				t.Fatalf("status %d error %q, want %d %q", code, errCode, tt.wantCode, tt.wantErr)
			}
			if len(store.writes) != tt.wantWrites {
				t.Fatalf("writes = %d, want %d", len(store.writes), tt.wantWrites)
			}
			if tt.revoker != nil && len(tt.revoker.revoked) != tt.wantRevoke {
				t.Fatalf("revocations = %d, want %d", len(tt.revoker.revoked), tt.wantRevoke)
			}
		})
	}
}
