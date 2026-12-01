package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type Preference struct {
	UserID    uuid.UUID       `json:"user_id"`
	App       string          `json:"app"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}
