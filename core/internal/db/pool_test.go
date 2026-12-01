package db

import (
	"testing"
	"time"
)

func TestPoolConfigFromEnvDefaults(t *testing.T) {
	// No PHPANEL_DB_* set -> production defaults.
	t.Setenv("PHPANEL_DB_MAX_OPEN", "")
	t.Setenv("PHPANEL_DB_MAX_IDLE", "")
	t.Setenv("PHPANEL_DB_CONN_MAX_LIFETIME", "")
	t.Setenv("PHPANEL_DB_CONN_MAX_IDLE_TIME", "")

	got := PoolConfigFromEnv()
	want := DefaultPoolConfig()
	if got != want {
		t.Fatalf("defaults: got %+v, want %+v", got, want)
	}
}

func TestPoolConfigFromEnvOverrides(t *testing.T) {
	t.Setenv("PHPANEL_DB_MAX_OPEN", "120")
	t.Setenv("PHPANEL_DB_MAX_IDLE", "40")
	t.Setenv("PHPANEL_DB_CONN_MAX_LIFETIME", "1h")
	t.Setenv("PHPANEL_DB_CONN_MAX_IDLE_TIME", "90s")

	got := PoolConfigFromEnv()
	want := PoolConfig{
		MaxOpen:         120,
		MaxIdle:         40,
		ConnMaxLifetime: time.Hour,
		ConnMaxIdleTime: 90 * time.Second,
	}
	if got != want {
		t.Fatalf("overrides: got %+v, want %+v", got, want)
	}
}

func TestPoolConfigFromEnvRejectsInvalid(t *testing.T) {
	def := DefaultPoolConfig()

	// MaxOpen must be > 0; MaxIdle accepts >= 0. Unparseable durations
	// and non-numeric ints fall back to the defaults rather than
	// silently zeroing the pool.
	t.Setenv("PHPANEL_DB_MAX_OPEN", "0")
	t.Setenv("PHPANEL_DB_MAX_IDLE", "-5")
	t.Setenv("PHPANEL_DB_CONN_MAX_LIFETIME", "nope")
	t.Setenv("PHPANEL_DB_CONN_MAX_IDLE_TIME", "-1s")

	got := PoolConfigFromEnv()
	if got.MaxOpen != def.MaxOpen {
		t.Errorf("MaxOpen=0 should fall back to %d, got %d", def.MaxOpen, got.MaxOpen)
	}
	if got.MaxIdle != def.MaxIdle {
		t.Errorf("negative MaxIdle should fall back to %d, got %d", def.MaxIdle, got.MaxIdle)
	}
	if got.ConnMaxLifetime != def.ConnMaxLifetime {
		t.Errorf("unparseable lifetime should fall back to %s, got %s", def.ConnMaxLifetime, got.ConnMaxLifetime)
	}
	if got.ConnMaxIdleTime != def.ConnMaxIdleTime {
		t.Errorf("negative idle time should fall back to %s, got %s", def.ConnMaxIdleTime, got.ConnMaxIdleTime)
	}
}

func TestPoolConfigFromEnvAllowsZeroIdle(t *testing.T) {
	// MaxIdle=0 is a legitimate operator choice (no warm pool); the
	// >= 0 guard must let it through rather than treating it as unset.
	t.Setenv("PHPANEL_DB_MAX_OPEN", "10")
	t.Setenv("PHPANEL_DB_MAX_IDLE", "0")
	t.Setenv("PHPANEL_DB_CONN_MAX_LIFETIME", "")
	t.Setenv("PHPANEL_DB_CONN_MAX_IDLE_TIME", "")

	got := PoolConfigFromEnv()
	if got.MaxIdle != 0 {
		t.Fatalf("MaxIdle=0 should be honored, got %d", got.MaxIdle)
	}
}

func TestPoolConfigFromEnvAllowsZeroDurations(t *testing.T) {
	t.Setenv("PHPANEL_DB_MAX_OPEN", "")
	t.Setenv("PHPANEL_DB_MAX_IDLE", "")
	t.Setenv("PHPANEL_DB_CONN_MAX_LIFETIME", "0")
	t.Setenv("PHPANEL_DB_CONN_MAX_IDLE_TIME", "0s")

	got := PoolConfigFromEnv()
	if got.ConnMaxLifetime != 0 {
		t.Fatalf("ConnMaxLifetime=0 should be honored, got %s", got.ConnMaxLifetime)
	}
	if got.ConnMaxIdleTime != 0 {
		t.Fatalf("ConnMaxIdleTime=0 should be honored, got %s", got.ConnMaxIdleTime)
	}
}
