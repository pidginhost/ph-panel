package models

import (
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
)

// AppCatalog is the panel-side record for an operator-authored app
// manifest. The manifest column stores the full appmanifest.Manifest
// as JSONB so the installer can fetch it without a second lookup.
type AppCatalog struct {
	ID          uuid.UUID            `json:"id"`
	Slug        string               `json:"slug"`
	Name        string               `json:"name"`
	Version     string               `json:"version"`
	Category    string               `json:"category"`
	Icon        string               `json:"icon"`
	Description string               `json:"description"`
	Enabled     bool                 `json:"enabled"`
	Manifest    appmanifest.Manifest `json:"manifest"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
}
