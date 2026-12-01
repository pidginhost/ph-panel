package models

import (
	"time"

	"github.com/google/uuid"
)

// WhitelabelSettings holds branding and contact customization for an owner or reseller.
type WhitelabelSettings struct {
	ID             uuid.UUID `json:"id"`
	UserID         uuid.UUID `json:"user_id"`
	BrandName      string    `json:"brand_name"`
	LogoURL        string    `json:"logo_url"`
	PrimaryColor   string    `json:"primary_color"`
	ContactEmail   string    `json:"contact_email"`
	ContactPhone   string    `json:"contact_phone"`
	ContactURL     string    `json:"contact_url"`
	ClientURLPath  string    `json:"client_url_path"`
	ClientHostname string    `json:"client_hostname"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
