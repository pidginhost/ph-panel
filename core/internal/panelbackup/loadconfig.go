package panelbackup

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// LoadConfig assembles a Config from databaseURL and the restic-native
// environment variables an operator already knows: RESTIC_REPOSITORY,
// RESTIC_PASSWORD (or RESTIC_PASSWORD_FILE), and the AWS_* credentials
// for S3 repositories. getenv is injected so callers and tests control
// the source; production passes os.Getenv. PANEL_BACKUP_STAGE_DIR
// overrides the staging directory for hosts where /var/lib is small.
// PANEL_BACKUP_KEEP_DAILY sets the retention policy; unset keeps every
// snapshot.
func LoadConfig(databaseURL string, getenv func(string) string) (Config, error) {
	password := getenv("RESTIC_PASSWORD")
	if password == "" {
		if file := getenv("RESTIC_PASSWORD_FILE"); file != "" {
			raw, err := os.ReadFile(file) // #nosec G304 -- operator-supplied password file path, same trust level as the env var itself
			if err != nil {
				return Config{}, fmt.Errorf("panelbackup: read RESTIC_PASSWORD_FILE: %w", err)
			}
			password = strings.TrimRight(string(raw), "\r\n")
		}
	}
	cfg := Config{
		DatabaseURL:    databaseURL,
		ResticRepo:     getenv("RESTIC_REPOSITORY"),
		ResticPassword: password,
		S3AccessKey:    getenv("AWS_ACCESS_KEY_ID"),
		S3SecretKey:    getenv("AWS_SECRET_ACCESS_KEY"),
		S3Region:       getenv("AWS_DEFAULT_REGION"),
		S3Endpoint:     getenv("AWS_S3_ENDPOINT"),
		StageRoot:      getenv("PANEL_BACKUP_STAGE_DIR"),
	}
	if raw := getenv("PANEL_BACKUP_KEEP_DAILY"); raw != "" {
		keep, err := strconv.Atoi(raw)
		if err != nil || keep < 0 {
			return Config{}, fmt.Errorf("panelbackup: PANEL_BACKUP_KEEP_DAILY must be a non-negative integer, got %q", raw)
		}
		cfg.KeepDaily = keep
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
