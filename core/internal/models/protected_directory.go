package models

import (
	"time"

	"github.com/google/uuid"
)

type ProtectedDirectory struct {
	ID        uuid.UUID                `json:"id"`
	AccountID uuid.UUID                `json:"account_id"`
	DomainID  uuid.UUID                `json:"domain_id"`
	Path      string                   `json:"path"`
	Realm     string                   `json:"realm"`
	Users     []ProtectedDirectoryUser `json:"users,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	UpdatedAt time.Time                `json:"updated_at"`
}

type ProtectedDirectoryUser struct {
	ID                   uuid.UUID `json:"id"`
	ProtectedDirectoryID uuid.UUID `json:"protected_directory_id"`
	Username             string    `json:"username"`
	PasswordHash         string    `json:"-"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}
