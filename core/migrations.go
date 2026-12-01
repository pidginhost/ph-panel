package core

import "embed"

// MigrationsFS contains all SQL migration files.
//
//go:embed migrations
var MigrationsFS embed.FS
