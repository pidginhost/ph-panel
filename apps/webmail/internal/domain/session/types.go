// Package session owns persisted webmail browser sessions.
//
// The repo persists webmail_session rows. The service encrypts the IMAP
// password with cryptobox before handing the row to the repo.
package session

import (
	"net"
	"time"

	"github.com/google/uuid"
)

// Session is one authenticated webmail browser session. IMAPPasswordEnc
// is the cryptobox-encrypted IMAP password; never log it, never return
// it from an HTTP handler.
type Session struct {
	ID              uuid.UUID
	EmailAccountID  uuid.UUID
	OwnerEmail      string
	CSRFToken       string
	IMAPPasswordEnc []byte
	IP              net.IP
	UserAgent       string
	CreatedAt       time.Time
	LastSeenAt      time.Time
	ExpiresAt       time.Time
}

// CreateInput is the value object the repo's Create accepts. The service
// is responsible for filling IMAPPasswordEnc (encrypted) and CSRFToken
// (random). AuthVersion comes from the lookup before IMAP authentication.
type CreateInput struct {
	EmailAccountID  uuid.UUID
	AuthVersion     uuid.UUID
	OwnerEmail      string
	CSRFToken       string
	IMAPPasswordEnc []byte
	IP              net.IP
	UserAgent       string
	ExpiresAt       time.Time
}
