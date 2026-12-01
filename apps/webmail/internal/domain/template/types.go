// Package template owns the webmail_template store + Template/* RPC
// business logic. Templates are panel-local (the agent does not host
// them); a draft forked from a template carries `source_template_id`
// in webmail_draft_index so the audit pointer survives template
// deletion.
package template

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Template is one webmail_template row.
type Template struct {
	ID               uuid.UUID
	EmailAccountID   uuid.UUID
	Name             string
	Subject          string
	BodyText         string
	BodyHTML         string
	AttachmentHashes []string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Wire is the SPA-facing shape. The repo + service surface uses
// Template; the JMAP-envelope methods package projects to this.
type Wire struct {
	ID               uuid.UUID `json:"id"`
	Name             string    `json:"name"`
	Subject          string    `json:"subject"`
	BodyText         string    `json:"body_text"`
	BodyHTML         string    `json:"body_html,omitempty"`
	AttachmentHashes []string  `json:"attachment_hashes"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Sentinel errors. Callers test with errors.Is.
var (
	// ErrNotFound is returned by Get / Delete when no row matches.
	ErrNotFound = errors.New("template: not found")

	// ErrInvalidAccountID is returned before tenant-scoped calls cross
	// the SQL boundary with an empty mailbox id.
	ErrInvalidAccountID = errors.New("template: invalid account id")

	// ErrInvalidTemplateID is returned when a call that targets an
	// existing template receives uuid.Nil as the template id.
	ErrInvalidTemplateID = errors.New("template: invalid template id")

	// ErrNameTooLong / ErrSubjectTooLong / ErrBodyTooLarge mirror
	// the migration CHECK constraints so the service rejects bad
	// input before the SQL boundary.
	ErrNameTooLong           = errors.New("template: name exceeds 128 bytes")
	ErrSubjectTooLong        = errors.New("template: subject exceeds 998 bytes")
	ErrBodyTooLarge          = errors.New("template: body exceeds 1 MiB")
	ErrTooManyAttachments    = errors.New("template: more than 32 attachment hashes")
	ErrInvalidAttachmentHash = errors.New("template: attachment hash must be 64 lowercase hex characters")
	ErrEmptyName             = errors.New("template: name cannot be empty")
)
