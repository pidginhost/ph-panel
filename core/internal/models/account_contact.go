package models

import (
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AccountContact is private to the managing provider. Keep it off Account,
// which is also returned to tenants and forwarded to other components.
type AccountContact struct {
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Email     string `json:"email,omitempty"`
}

// Normalize validates operator-supplied names and, for external contacts,
// a single bare email address. A manual account uses its existing login email.
func (c *AccountContact) Normalize(external bool) bool {
	for _, s := range []string{c.FirstName, c.LastName, c.Email} {
		if strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return false
		}
	}
	c.FirstName = strings.TrimSpace(c.FirstName)
	c.LastName = strings.TrimSpace(c.LastName)
	c.Email = strings.TrimSpace(c.Email)
	if utf8.RuneCountInString(c.FirstName) > 100 || utf8.RuneCountInString(c.LastName) > 100 {
		return false
	}
	if !external {
		return c.Email == ""
	}
	address, err := mail.ParseAddress(c.Email)
	return err == nil && address.Address == c.Email && len(c.Email) <= 254
}
