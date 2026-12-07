package main

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// fakeOwnerStore is an in-memory ownerStore for unit tests (no DB).
type fakeOwnerStore struct {
	users       []models.User
	created     *models.User
	updatedID   uuid.UUID
	updatedHash string
}

func (f *fakeOwnerStore) ListByRole(_ context.Context, role string, _, _ int) ([]models.User, int, error) {
	var out []models.User
	for _, u := range f.users {
		if u.Role == role {
			out = append(out, u)
		}
	}
	return out, len(out), nil
}

func (f *fakeOwnerStore) FindByUsername(_ context.Context, username string) (*models.User, error) {
	for i := range f.users {
		if f.users[i].Username == username {
			return &f.users[i], nil
		}
	}
	return nil, nil
}

func (f *fakeOwnerStore) Create(_ context.Context, u *models.User) error {
	u.ID = uuid.New()
	f.created = u
	f.users = append(f.users, *u)
	return nil
}

func (f *fakeOwnerStore) UpdatePassword(_ context.Context, id uuid.UUID, hash string) error {
	f.updatedID = id
	f.updatedHash = hash
	return nil
}

func ownerOpts(force bool) createOwnerOpts {
	return createOwnerOpts{username: "admin", email: "admin@example.com", password: "s3cret-pw", force: force}
}

func TestApplyCreateOwner_CreatesWhenAbsent(t *testing.T) {
	store := &fakeOwnerStore{}
	msg, err := applyCreateOwner(context.Background(), store, ownerOpts(false))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.created == nil {
		t.Fatal("expected an owner to be created")
	}
	if store.created.Role != models.RoleOwner {
		t.Fatalf("role = %q, want owner", store.created.Role)
	}
	if store.created.Status != models.StatusActive {
		t.Fatalf("status = %q, want active", store.created.Status)
	}
	if !auth.CheckPassword(store.created.PasswordHash, "s3cret-pw") {
		t.Fatal("stored hash does not verify against the password")
	}
	if msg == "" {
		t.Fatal("expected a status message")
	}
}

func TestApplyCreateOwner_NoOpWhenOwnerExists(t *testing.T) {
	store := &fakeOwnerStore{users: []models.User{
		{ID: uuid.New(), Username: "admin", Role: models.RoleOwner, Status: models.StatusActive},
	}}
	msg, err := applyCreateOwner(context.Background(), store, ownerOpts(false))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.created != nil {
		t.Fatal("must not create a second owner")
	}
	if store.updatedHash != "" {
		t.Fatal("must not change the existing password without --force")
	}
	if msg != "owner already exists; leaving it unchanged" {
		t.Fatalf("msg = %q", msg)
	}
}

func TestApplyCreateOwner_ForceUpdatesPassword(t *testing.T) {
	existing := models.User{ID: uuid.New(), Username: "admin", Role: models.RoleOwner, Status: models.StatusActive}
	store := &fakeOwnerStore{users: []models.User{existing}}
	_, err := applyCreateOwner(context.Background(), store, ownerOpts(true))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.created != nil {
		t.Fatal("force on an existing owner must update, not create")
	}
	if store.updatedID != existing.ID {
		t.Fatalf("updated id = %v, want %v", store.updatedID, existing.ID)
	}
	if !auth.CheckPassword(store.updatedHash, "s3cret-pw") {
		t.Fatal("updated hash does not verify")
	}
}

func TestApplyCreateOwner_ErrorsOnNonOwnerUsernameCollision(t *testing.T) {
	// No owner exists yet, but a reseller already holds the username.
	store := &fakeOwnerStore{users: []models.User{
		{ID: uuid.New(), Username: "admin", Role: models.RoleReseller, Status: models.StatusActive},
	}}
	if _, err := applyCreateOwner(context.Background(), store, ownerOpts(false)); err == nil {
		t.Fatal("expected an error on non-owner username collision")
	}
}

func TestParseCreateOwnerArgs_RequiresEmailAndPassword(t *testing.T) {
	if _, err := parseCreateOwnerArgs([]string{"--password", "x"}, strings.NewReader("")); err == nil {
		t.Fatal("expected error when --email missing")
	}
	if _, err := parseCreateOwnerArgs([]string{"--email", "a@b.co"}, strings.NewReader("")); err == nil {
		t.Fatal("expected error when --password missing")
	}
}

func TestParseCreateOwnerArgs_DefaultsUsernameToAdmin(t *testing.T) {
	o, err := parseCreateOwnerArgs([]string{"--email", "a@b.co", "--password", "pw"}, strings.NewReader(""))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if o.username != "admin" {
		t.Fatalf("username = %q, want admin", o.username)
	}
}

func TestApplyCreateOwner_ForceWithDifferentUsernameUpdatesExistingOwner(t *testing.T) {
	existing := models.User{ID: uuid.New(), Username: "root", Role: models.RoleOwner, Status: models.StatusActive}
	store := &fakeOwnerStore{users: []models.User{existing}}
	o := createOwnerOpts{username: "admin", email: "admin@example.com", password: "s3cret-pw", force: true}
	_, err := applyCreateOwner(context.Background(), store, o)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.created != nil {
		t.Fatal("force must not create a second owner when one already exists")
	}
	if store.updatedID != existing.ID {
		t.Fatalf("updated id = %v, want existing owner %v", store.updatedID, existing.ID)
	}
	if !auth.CheckPassword(store.updatedHash, "s3cret-pw") {
		t.Fatal("updated hash does not verify against the password")
	}
}

// --password-stdin keeps the password out of argv, where any local user
// can read it through ps or /proc. deploy/bare-vm/install.sh uses it.
func TestParseCreateOwnerArgs_ReadsPasswordFromStdin(t *testing.T) {
	o, err := parseCreateOwnerArgs([]string{"--email", "a@b.co", "--password-stdin"}, strings.NewReader("s3cret-pw\nignored\n"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if o.password != "s3cret-pw" {
		t.Fatalf("password = %q, want the first stdin line without its newline", o.password)
	}

	o, err = parseCreateOwnerArgs([]string{"--email", "a@b.co", "--password-stdin"}, strings.NewReader("no-newline"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if o.password != "no-newline" {
		t.Fatalf("password = %q, want the unterminated stdin line", o.password)
	}
}

func TestParseCreateOwnerArgs_PasswordStdinRejectsEmptyAndConflicts(t *testing.T) {
	if _, err := parseCreateOwnerArgs([]string{"--email", "a@b.co", "--password-stdin"}, strings.NewReader("\n")); err == nil {
		t.Fatal("expected error when stdin holds no password")
	}
	if _, err := parseCreateOwnerArgs([]string{"--email", "a@b.co", "--password", "pw", "--password-stdin"}, strings.NewReader("other\n")); err == nil {
		t.Fatal("expected error when both --password and --password-stdin are given")
	}
}
