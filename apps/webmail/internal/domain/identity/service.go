package identity

import (
	"context"
	"errors"
	"net/mail"
	"strings"

	"github.com/google/uuid"
)

// Service is the policy layer on top of Repo. It enforces the
// from_email allowlist and keeps existing-row operations scoped to one
// email_account_id.
type Service struct {
	repo identityStore
}

type identityStore interface {
	Create(ctx context.Context, i Identity) (Identity, error)
	ListForAccount(ctx context.Context, accountID uuid.UUID) ([]Identity, error)
	GetForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID) (Identity, error)
	UpdateForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error)
	DeleteForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID) error
}

// NewService constructs a Service.
func NewService(repo *Repo) *Service {
	return &Service{repo: repo}
}

// AllowedFrom returns the from_email values that may be used for a mailbox.
// Phase 1 returns the mailbox owner address only.
//
// Alias support belongs to later mail-policy work. That path should consult
// panel-approved sender data and return the owner address plus approved aliases.
func AllowedFrom(ownerEmail string) []string {
	owner, err := normalizeEmailAddress(ownerEmail)
	if err != nil {
		return nil
	}
	return []string{owner}
}

var (
	// ErrFromNotAllowed is returned when a Create or Update attempts to set a
	// syntactically valid from_email outside the mailbox's allowlist.
	ErrFromNotAllowed = errors.New("identity: from_email not allowed for this mailbox")
	// ErrInvalidEmail is returned when owner_email, from_email, or reply_to is
	// empty, malformed, or not a plain mailbox address.
	ErrInvalidEmail = errors.New("identity: invalid email address")
	// ErrInvalidHeaderValue is returned when a display-name value contains
	// bytes that can break an RFC 5322 header line.
	ErrInvalidHeaderValue = errors.New("identity: invalid header value")
)

// Create validates the from_email against the mailbox owner allowlist,
// stamps the mailbox identifiers onto the row, and persists it.
func (s *Service) Create(ctx context.Context, accountID uuid.UUID, ownerEmail string, i Identity) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if err := validateScopedAccountID(accountID); err != nil {
		return Identity{}, err
	}
	owner, err := normalizeEmailAddress(ownerEmail)
	if err != nil {
		return Identity{}, err
	}
	from, err := normalizeEmailAddress(i.FromEmail)
	if err != nil {
		return Identity{}, err
	}
	if !fromAllowedNormalized(from, AllowedFrom(owner)) {
		return Identity{}, ErrFromNotAllowed
	}
	replyTo, err := normalizeOptionalEmailAddress(i.ReplyTo)
	if err != nil {
		return Identity{}, err
	}
	if !validHeaderText(i.DisplayName) {
		return Identity{}, ErrInvalidHeaderValue
	}
	i.EmailAccountID = accountID
	i.OwnerEmail = owner
	i.FromEmail = from
	i.ReplyTo = replyTo
	return s.repo.Create(ctx, i)
}

// List returns the identities for one mailbox.
func (s *Service) List(ctx context.Context, accountID uuid.UUID) ([]Identity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.repo.ListForAccount(ctx, accountID)
}

// Get returns one identity that belongs to accountID.
func (s *Service) Get(ctx context.Context, accountID uuid.UUID, id uuid.UUID) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	return s.repo.GetForAccount(ctx, accountID, id)
}

// Update validates from_email transitions and updates one identity that
// belongs to accountID.
func (s *Service) Update(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if p.DisplayName != nil && !validHeaderText(*p.DisplayName) {
		return Identity{}, ErrInvalidHeaderValue
	}
	if p.ReplyTo != nil {
		replyTo, err := normalizeOptionalEmailAddress(*p.ReplyTo)
		if err != nil {
			return Identity{}, err
		}
		p.ReplyTo = &replyTo
	}
	if p.FromEmail != nil {
		from, err := normalizeEmailAddress(*p.FromEmail)
		if err != nil {
			return Identity{}, err
		}
		existing, err := s.repo.GetForAccount(ctx, accountID, id)
		if err != nil {
			return Identity{}, err
		}
		if !fromAllowedNormalized(from, AllowedFrom(existing.OwnerEmail)) {
			return Identity{}, ErrFromNotAllowed
		}
		p.FromEmail = &from
	}

	return s.repo.UpdateForAccount(ctx, accountID, id, p)
}

// Delete removes an identity. Missing rows return nil.
func (s *Service) Delete(ctx context.Context, accountID uuid.UUID, id uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.repo.DeleteForAccount(ctx, accountID, id)
}

// fromAllowed reports whether candidate is in the AllowedFrom set for owner.
func fromAllowed(candidate, ownerEmail string) bool {
	target, err := normalizeEmailAddress(candidate)
	if err != nil {
		return false
	}
	return fromAllowedNormalized(target, AllowedFrom(ownerEmail))
}

func fromAllowedNormalized(candidate string, allowed []string) bool {
	for _, a := range allowed {
		if a == candidate {
			return true
		}
	}
	return false
}

func normalizeOptionalEmailAddress(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return normalizeEmailAddress(raw)
}

func normalizeEmailAddress(raw string) (string, error) {
	addr := strings.ToLower(strings.TrimSpace(raw))
	if addr == "" || strings.ContainsAny(addr, "\r\n\x00") {
		return "", ErrInvalidEmail
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || parsed.Name != "" || parsed.Address != addr {
		return "", ErrInvalidEmail
	}
	return addr, nil
}

func validHeaderText(s string) bool {
	return !strings.ContainsAny(s, "\r\n\x00")
}
