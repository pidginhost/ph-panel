// Package db is the panel's PostgreSQL connection helper. Holds
// the pool sizing knobs in one place — operators tune via the
// environment without recompiling the binary.
package db

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"time"

	_ "github.com/lib/pq"
)

// PoolConfig captures the four database/sql tunables that matter
// in production. Defaults are sized for a single-panel deployment
// against Postgres' stock max_connections=100, leaving headroom
// for migrations, ops sessions, and a hot-standby replica that
// shares the cluster.
//
//   - MaxOpen: hard cap on parallel connections. Saturates around
//     P99 query latency × tenant write rate.
//   - MaxIdle: pool warmth — how many connections to keep when
//     traffic dips. Higher = lower reconnect cost on burst.
//   - ConnMaxLifetime: recycle target so a long-running panel
//     doesn't accumulate stale connections (Postgres can drop
//     connections silently after idle_in_transaction_session_timeout).
//   - ConnMaxIdleTime: idle-only kill so the pool right-sizes
//     during quiet periods.
//
// Each is overridable via PHPANEL_DB_* env so an operator can
// tune without touching the binary.
type PoolConfig struct {
	MaxOpen         int
	MaxIdle         int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultPoolConfig returns the production-ready defaults.
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		MaxOpen:         25,
		MaxIdle:         10,
		ConnMaxLifetime: 30 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
	}
}

// PoolConfigFromEnv reads PHPANEL_DB_MAX_OPEN, PHPANEL_DB_MAX_IDLE,
// PHPANEL_DB_CONN_MAX_LIFETIME, PHPANEL_DB_CONN_MAX_IDLE_TIME and
// falls back to DefaultPoolConfig for any unset / unparseable
// value. Durations accept Go-style literals ("30m", "1h", "90s");
// "0" disables the corresponding database/sql timer.
func PoolConfigFromEnv() PoolConfig {
	cfg := DefaultPoolConfig()
	if v := os.Getenv("PHPANEL_DB_MAX_OPEN"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.MaxOpen = n
		}
	}
	if v := os.Getenv("PHPANEL_DB_MAX_IDLE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.MaxIdle = n
		}
	}
	if v := os.Getenv("PHPANEL_DB_CONN_MAX_LIFETIME"); v != "" {
		if d, ok := parseNonNegativeDuration(v); ok {
			cfg.ConnMaxLifetime = d
		}
	}
	if v := os.Getenv("PHPANEL_DB_CONN_MAX_IDLE_TIME"); v != "" {
		if d, ok := parseNonNegativeDuration(v); ok {
			cfg.ConnMaxIdleTime = d
		}
	}
	return cfg
}

func parseNonNegativeDuration(value string) (time.Duration, bool) {
	if value == "0" {
		return 0, true
	}
	d, err := time.ParseDuration(value)
	return d, err == nil && d >= 0
}

// Connect opens the pool and applies PoolConfigFromEnv. Pings
// once before returning so a misconfigured DATABASE_URL fails
// the panel boot instead of waiting for the first request.
func Connect(databaseURL string) (*sql.DB, error) {
	db, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("sql.Open: %w", err)
	}
	cfg := PoolConfigFromEnv()
	db.SetMaxOpenConns(cfg.MaxOpen)
	db.SetMaxIdleConns(cfg.MaxIdle)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	return db, nil
}
