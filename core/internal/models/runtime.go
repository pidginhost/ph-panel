package models

import (
	"time"

	"github.com/google/uuid"
)

// Runtime is the panel-side definition of a runtime version the
// admin SPA exposes for CRUD. Mirrors the agent's on-disk YAML
// shape so the SetRuntimes RPC can marshal one-to-one.
type Runtime struct {
	ID             uuid.UUID              `json:"id"`
	Name           string                 `json:"name"`
	Version        string                 `json:"version"`
	Binary         string                 `json:"binary"`
	Args           []string               `json:"args"`
	SocketType     string                 `json:"socket_type"`
	Packages       map[string][]string    `json:"packages"`
	ConfigTemplate string                 `json:"config_template"`
	NsjailProfile  string                 `json:"nsjail_profile"`
	Env            map[string]string      `json:"env"`
	HealthCheck    RuntimeHealthCheckSpec `json:"health_check"`
	Scope          []string               `json:"scope"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`

	// BuiltIn marks a synthesized, read-only entry for a runtime the
	// agent ships embedded (php/node/python/static). It is never
	// persisted — the panel `runtimes` table only holds operator-managed
	// rows. The admin runtime list merges these in (BuiltIn=true, zero ID)
	// so the operator sees the same stacks tenants can already pick, while
	// the SPA hides edit/delete for them. Catalog rows always have
	// BuiltIn=false.
	BuiltIn bool `json:"built_in"`
}

// RuntimeHealthCheckSpec is the panel-side mirror of the agent's
// HealthCheckDef. Plain struct so the JSONB column round-trips
// cleanly.
type RuntimeHealthCheckSpec struct {
	Type    string `json:"type"`
	Timeout string `json:"timeout"`
	Path    string `json:"path"`
}
