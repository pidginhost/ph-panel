package models

import (
	"time"

	"github.com/google/uuid"
)

// A mailbox is active or deleted. Taking part of an active mailbox out of
// service is a MailboxSuspension, not a status.
const (
	EmailStatusActive  = "active"
	EmailStatusDeleted = "deleted"
)

type EmailAccount struct {
	ID                   uuid.UUID     `json:"id"`
	AccountID            uuid.UUID     `json:"account_id"`
	DomainID             uuid.UUID     `json:"domain_id"`
	LocalPart            string        `json:"local_part"`
	PasswordHash         string        `json:"-"`
	QuotaMB              int           `json:"quota_mb"`
	UsedMB               int           `json:"used_mb"`
	Status               string        `json:"status"`
	AutoresponderEnabled bool          `json:"autoresponder_enabled"`
	AutoresponderSubject string        `json:"autoresponder_subject"`
	AutoresponderBody    string        `json:"autoresponder_body"`
	Filters              []EmailFilter `json:"filters"`
	LoginSuspended       bool          `json:"login_suspended"`
	IncomingSuspended    bool          `json:"incoming_suspended"`
	OutgoingSuspended    bool          `json:"outgoing_suspended"`
	DomainName           string        `json:"domain_name,omitempty"`
	CreatedAt            time.Time     `json:"created_at"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

// MailboxSuspension names the parts of a mailbox's service that are
// withdrawn. Each is independent; all false is a mailbox in full service.
type MailboxSuspension struct {
	// Login refuses IMAP, POP3, DAV, webmail and SMTP sending for the
	// mailbox's own login. Mail still arrives.
	Login bool `json:"login"`
	// Incoming refuses mail to the address, forwarded copies included.
	Incoming bool `json:"incoming"`
	// Outgoing refuses sending from the mailbox and pauses its
	// autoresponder and redirect filters.
	Outgoing bool `json:"outgoing"`
}

// Suspension returns the mailbox's suspension flags.
func (e *EmailAccount) Suspension() MailboxSuspension {
	return MailboxSuspension{Login: e.LoginSuspended, Incoming: e.IncomingSuspended, Outgoing: e.OutgoingSuspended}
}

// Address returns the full email address (local_part@domain).
func (e *EmailAccount) Address(domainName string) string {
	return e.LocalPart + "@" + domainName
}

type EmailFilter struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Field       string `json:"field"`
	Operator    string `json:"operator"`
	Value       string `json:"value"`
	Action      string `json:"action"`
	Destination string `json:"destination,omitempty"`
}

type EmailForwarder struct {
	ID          uuid.UUID `json:"id"`
	AccountID   uuid.UUID `json:"account_id"`
	DomainID    uuid.UUID `json:"domain_id"`
	Source      string    `json:"source"`
	Destination string    `json:"destination"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}
