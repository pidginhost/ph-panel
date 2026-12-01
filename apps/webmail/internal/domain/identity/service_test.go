package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// TestAllowedFromOwnerOnly pins the Phase 1 policy: AllowedFrom returns the
// mailbox owner address only, lowercased and trimmed. Alias support arrives
// in a later mail-policy spec.
func TestAllowedFromOwnerOnly(t *testing.T) {
	got := AllowedFrom("User@Example.com ")
	if len(got) != 1 {
		t.Fatalf("AllowedFrom length: got %d, want 1: %+v", len(got), got)
	}
	if got[0] != "user@example.com" {
		t.Fatalf("AllowedFrom[0]: got %q, want %q", got[0], "user@example.com")
	}
}

func TestAllowedFromInvalidOwnerReturnsNoAddresses(t *testing.T) {
	if got := AllowedFrom(""); len(got) != 0 {
		t.Fatalf("AllowedFrom empty owner: got %+v, want empty", got)
	}
	if got := AllowedFrom("User <user@example.com>"); len(got) != 0 {
		t.Fatalf("AllowedFrom display address: got %+v, want empty", got)
	}
}

// TestFromAllowed covers the internal helper that drives Create/Update
// validation. It must be case-insensitive and tolerate whitespace.
func TestFromAllowed(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		owner     string
		want      bool
	}{
		{"exact match", "user@example.com", "user@example.com", true},
		{"case insensitive", "User@Example.com", "user@example.com", true},
		{"trims candidate", " user@example.com ", "user@example.com", true},
		{"trims owner", "user@example.com", " User@Example.COM ", true},
		{"different mailbox", "other@example.com", "user@example.com", false},
		{"empty candidate", "", "user@example.com", false},
		{"empty owner", "", "", false},
		{"display address candidate", "User <user@example.com>", "user@example.com", false},
		{"display address owner", "user@example.com", "User <user@example.com>", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fromAllowed(tc.candidate, tc.owner); got != tc.want {
				t.Fatalf("fromAllowed(%q,%q) = %v, want %v", tc.candidate, tc.owner, got, tc.want)
			}
		})
	}
}

func TestServiceCreateNormalizesAllowedAddresses(t *testing.T) {
	store := &stubIdentityStore{}
	svc := &Service{repo: store}
	accountID := uuid.New()

	created, err := svc.Create(context.Background(), accountID, " User@Example.COM ", Identity{
		DisplayName: "User",
		FromEmail:   "USER@Example.COM ",
		ReplyTo:     " Reply@Example.COM ",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if store.createCalls != 1 {
		t.Fatalf("create calls: got %d, want 1", store.createCalls)
	}
	if created.EmailAccountID != accountID {
		t.Fatalf("account id: got %v, want %v", created.EmailAccountID, accountID)
	}
	if created.OwnerEmail != "user@example.com" {
		t.Fatalf("owner email: got %q", created.OwnerEmail)
	}
	if created.FromEmail != "user@example.com" {
		t.Fatalf("from email: got %q", created.FromEmail)
	}
	if created.ReplyTo != "reply@example.com" {
		t.Fatalf("reply-to: got %q", created.ReplyTo)
	}
}

func TestServiceCreateRejectsNilAccountID(t *testing.T) {
	store := &stubIdentityStore{}
	svc := &Service{repo: store}

	_, err := svc.Create(context.Background(), uuid.Nil, "user@example.com", Identity{
		FromEmail: "user@example.com",
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("create error: got %v, want ErrNotFound", err)
	}
	if store.createCalls != 0 {
		t.Fatalf("create calls: got %d, want 0", store.createCalls)
	}
}

func TestServiceCreateRejectsInvalidOrUnapprovedAddress(t *testing.T) {
	cases := []struct {
		name  string
		owner string
		in    Identity
		want  error
	}{
		{
			name:  "invalid owner",
			owner: "",
			in:    Identity{FromEmail: "user@example.com"},
			want:  ErrInvalidEmail,
		},
		{
			name:  "invalid from",
			owner: "user@example.com",
			in:    Identity{FromEmail: "User <user@example.com>"},
			want:  ErrInvalidEmail,
		},
		{
			name:  "unapproved from",
			owner: "user@example.com",
			in:    Identity{FromEmail: "other@example.com"},
			want:  ErrFromNotAllowed,
		},
		{
			name:  "invalid reply-to",
			owner: "user@example.com",
			in:    Identity{FromEmail: "user@example.com", ReplyTo: "bad"},
			want:  ErrInvalidEmail,
		},
		{
			name:  "header break in display name",
			owner: "user@example.com",
			in:    Identity{DisplayName: "User\r\nBcc: other@example.com", FromEmail: "user@example.com"},
			want:  ErrInvalidHeaderValue,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &stubIdentityStore{}
			svc := &Service{repo: store}
			_, err := svc.Create(context.Background(), uuid.New(), tc.owner, tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("create error: got %v, want %v", err, tc.want)
			}
			if store.createCalls != 0 {
				t.Fatalf("create calls: got %d, want 0", store.createCalls)
			}
		})
	}
}

func TestServiceUpdateScopesAndNormalizesPatch(t *testing.T) {
	accountID := uuid.New()
	identityID := uuid.New()
	store := &stubIdentityStore{
		getResult: Identity{
			ID:             identityID,
			EmailAccountID: accountID,
			OwnerEmail:     "User@Example.COM",
			FromEmail:      "user@example.com",
		},
	}
	svc := &Service{repo: store}
	from := " USER@Example.COM "
	replyTo := " Reply@Example.COM "

	updated, err := svc.Update(context.Background(), accountID, identityID, Patch{
		FromEmail: &from,
		ReplyTo:   &replyTo,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.ID != identityID {
		t.Fatalf("updated id: got %v, want %v", updated.ID, identityID)
	}
	if store.getAccountID != accountID || store.getID != identityID {
		t.Fatalf("get scope: account=%v id=%v", store.getAccountID, store.getID)
	}
	if store.updateAccountID != accountID || store.updateID != identityID {
		t.Fatalf("update scope: account=%v id=%v", store.updateAccountID, store.updateID)
	}
	if store.updatePatch.FromEmail == nil || *store.updatePatch.FromEmail != "user@example.com" {
		t.Fatalf("patch from_email: %+v", store.updatePatch.FromEmail)
	}
	if store.updatePatch.ReplyTo == nil || *store.updatePatch.ReplyTo != "reply@example.com" {
		t.Fatalf("patch reply_to: %+v", store.updatePatch.ReplyTo)
	}
}

func TestServiceUpdateRejectsUnapprovedFrom(t *testing.T) {
	accountID := uuid.New()
	identityID := uuid.New()
	store := &stubIdentityStore{
		getResult: Identity{
			ID:             identityID,
			EmailAccountID: accountID,
			OwnerEmail:     "user@example.com",
		},
	}
	svc := &Service{repo: store}
	from := "other@example.com"

	_, err := svc.Update(context.Background(), accountID, identityID, Patch{FromEmail: &from})
	if !errors.Is(err, ErrFromNotAllowed) {
		t.Fatalf("update error: got %v, want ErrFromNotAllowed", err)
	}
	if store.updateCalls != 0 {
		t.Fatalf("update calls: got %d, want 0", store.updateCalls)
	}
}

func TestServiceCreateHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := &stubIdentityStore{}
	svc := &Service{repo: store}

	_, err := svc.Create(ctx, uuid.New(), "user@example.com", Identity{FromEmail: "user@example.com"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("create error: got %v, want context.Canceled", err)
	}
	if store.createCalls != 0 {
		t.Fatalf("create calls: got %d, want 0", store.createCalls)
	}
}

type stubIdentityStore struct {
	createCalls int
	createInput Identity

	getAccountID uuid.UUID
	getID        uuid.UUID
	getResult    Identity
	getErr       error

	updateCalls     int
	updateAccountID uuid.UUID
	updateID        uuid.UUID
	updatePatch     Patch
	updateErr       error

	deleteAccountID uuid.UUID
	deleteID        uuid.UUID
	deleteErr       error
}

func (s *stubIdentityStore) Create(_ context.Context, i Identity) (Identity, error) {
	s.createCalls++
	s.createInput = i
	if i.ID == uuid.Nil {
		i.ID = uuid.New()
	}
	return i, nil
}

func (s *stubIdentityStore) ListForAccount(_ context.Context, _ uuid.UUID) ([]Identity, error) {
	return nil, nil
}

func (s *stubIdentityStore) GetForAccount(_ context.Context, accountID uuid.UUID, id uuid.UUID) (Identity, error) {
	s.getAccountID = accountID
	s.getID = id
	if s.getErr != nil {
		return Identity{}, s.getErr
	}
	if s.getResult.ID == uuid.Nil {
		s.getResult.ID = id
	}
	if s.getResult.EmailAccountID == uuid.Nil {
		s.getResult.EmailAccountID = accountID
	}
	return s.getResult, nil
}

func (s *stubIdentityStore) UpdateForAccount(_ context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error) {
	s.updateCalls++
	s.updateAccountID = accountID
	s.updateID = id
	s.updatePatch = p
	if s.updateErr != nil {
		return Identity{}, s.updateErr
	}
	out := s.getResult
	if out.ID == uuid.Nil {
		out.ID = id
	}
	if out.EmailAccountID == uuid.Nil {
		out.EmailAccountID = accountID
	}
	return out, nil
}

func (s *stubIdentityStore) DeleteForAccount(_ context.Context, accountID uuid.UUID, id uuid.UUID) error {
	s.deleteAccountID = accountID
	s.deleteID = id
	return s.deleteErr
}
