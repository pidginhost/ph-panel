package template

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// Service is the panel-side Template/* business logic. The service
// validates input shape against the migration's CHECK constraints
// before any SQL dispatch so the operator gets a clear error when
// the SPA ships oversized input.
type Service struct{ repo *Repo }

// NewService binds a Service to a Repo.
func NewService(repo *Repo) (*Service, error) {
	if repo == nil {
		return nil, errors.New("template: repo is nil")
	}
	return &Service{repo: repo}, nil
}

// Validate enforces the migration CHECK constraints on the in-memory
// shape. Exported so the methods package can fail fast before any
// SQL dispatch.
func Validate(in Template) error {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ErrEmptyName
	}
	if len(name) > 128 {
		return ErrNameTooLong
	}
	if len(in.Subject) > 998 {
		return ErrSubjectTooLong
	}
	if len(in.BodyText) > 1<<20 {
		return ErrBodyTooLarge
	}
	if len(in.BodyHTML) > 1<<20 {
		return ErrBodyTooLarge
	}
	if len(in.AttachmentHashes) > 32 {
		return ErrTooManyAttachments
	}
	for _, h := range in.AttachmentHashes {
		if !isLowercaseHex64(h) {
			return ErrInvalidAttachmentHash
		}
	}
	return nil
}

// Create inserts one template after validation.
func (s *Service) Create(ctx context.Context, in Template) (Template, error) {
	if err := validateAccountID(in.EmailAccountID); err != nil {
		return Template{}, err
	}
	if err := Validate(in); err != nil {
		return Template{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	return s.repo.Create(ctx, in)
}

// Update mutates an existing template after validation.
func (s *Service) Update(ctx context.Context, in Template) (Template, error) {
	if err := validateAccountID(in.EmailAccountID); err != nil {
		return Template{}, err
	}
	if err := validateTemplateID(in.ID); err != nil {
		return Template{}, err
	}
	if err := Validate(in); err != nil {
		return Template{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	return s.repo.Update(ctx, in)
}

// List returns every template row for the mailbox, alphabetised by
// name. Empty AttachmentHashes is rendered as an empty slice (never
// nil) so the SPA wire shape is stable.
func (s *Service) List(ctx context.Context, accountID uuid.UUID) ([]Template, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, accountID)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].AttachmentHashes == nil {
			rows[i].AttachmentHashes = []string{}
		}
	}
	return rows, nil
}

// Get returns one template by ID + mailbox.
func (s *Service) Get(ctx context.Context, accountID, id uuid.UUID) (Template, error) {
	if err := validateAccountID(accountID); err != nil {
		return Template{}, err
	}
	if err := validateTemplateID(id); err != nil {
		return Template{}, err
	}
	t, err := s.repo.Get(ctx, accountID, id)
	if err != nil {
		return Template{}, err
	}
	if t.AttachmentHashes == nil {
		t.AttachmentHashes = []string{}
	}
	return t, nil
}

// Delete removes one template.
func (s *Service) Delete(ctx context.Context, accountID, id uuid.UUID) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	if err := validateTemplateID(id); err != nil {
		return err
	}
	return s.repo.Delete(ctx, accountID, id)
}

// ToWire projects t to the SPA-facing JSON shape.
func (t Template) ToWire() Wire {
	hashes := t.AttachmentHashes
	if hashes == nil {
		hashes = []string{}
	}
	return Wire{
		ID:               t.ID,
		Name:             t.Name,
		Subject:          t.Subject,
		BodyText:         t.BodyText,
		BodyHTML:         t.BodyHTML,
		AttachmentHashes: hashes,
		CreatedAt:        t.CreatedAt,
		UpdatedAt:        t.UpdatedAt,
	}
}

func isLowercaseHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}
