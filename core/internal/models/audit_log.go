package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

const (
	AuditCreate   = "create"
	AuditUpdate   = "update"
	AuditDelete   = "delete"
	AuditSuspend  = "suspend"
	AuditActivate = "activate"
	AuditLogin    = "login"
	AuditLogout   = "logout"
	AuditAssign   = "assign"
	AuditEnable   = "enable"
	AuditDisable  = "disable"
)

type AuditLog struct {
	ActorType         string     `json:"actor_type"`
	ActorCredentialID *uuid.UUID `json:"actor_credential_id,omitempty"`
	OnBehalfOf        string     `json:"on_behalf_of,omitempty"`
	ID                uuid.UUID  `json:"id"`
	UserID            *uuid.UUID `json:"user_id"`
	// Username and UserEmail name the acting user on list responses. They
	// are read from the users table, not stored, and are empty once the
	// user is gone.
	Username     string          `json:"username,omitempty"`
	UserEmail    string          `json:"user_email,omitempty"`
	Role         string          `json:"role"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id,omitempty"`
	IPAddress    string          `json:"ip_address,omitempty"`
	Details      json.RawMessage `json:"details,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}
