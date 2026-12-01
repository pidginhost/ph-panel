package panelbackup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfig_ReadsResticAndAWSEnv(t *testing.T) {
	cfg, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(map[string]string{
		"RESTIC_REPOSITORY":      "s3:https://s3.example.net/panel",
		"RESTIC_PASSWORD":        "hunter2",
		"AWS_ACCESS_KEY_ID":      "AKIA",
		"AWS_SECRET_ACCESS_KEY":  "secret",
		"AWS_DEFAULT_REGION":     "eu-central",
		"AWS_S3_ENDPOINT":        "s3.example.net",
		"PANEL_BACKUP_STAGE_DIR": "/tmp/panelstage",
	}))
	require.NoError(t, err)
	assert.Equal(t, "postgres://u:p@h/paneldb", cfg.DatabaseURL)
	assert.Equal(t, "s3:https://s3.example.net/panel", cfg.ResticRepo)
	assert.Equal(t, "hunter2", cfg.ResticPassword)
	assert.Equal(t, "AKIA", cfg.S3AccessKey)
	assert.Equal(t, "secret", cfg.S3SecretKey)
	assert.Equal(t, "eu-central", cfg.S3Region)
	assert.Equal(t, "s3.example.net", cfg.S3Endpoint)
	assert.Equal(t, "/tmp/panelstage", cfg.StageRoot)
}

func TestLoadConfig_ReadsPasswordFromFile(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "pw")
	require.NoError(t, os.WriteFile(pwFile, []byte("file-secret\n"), 0o600))

	cfg, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(map[string]string{
		"RESTIC_REPOSITORY":    "/srv/repo",
		"RESTIC_PASSWORD_FILE": pwFile,
	}))
	require.NoError(t, err)
	assert.Equal(t, "file-secret", cfg.ResticPassword, "trailing newline must be trimmed")
}

func TestLoadConfig_MissingRepoIsError(t *testing.T) {
	_, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(map[string]string{
		"RESTIC_PASSWORD": "pw",
	}))
	assert.Error(t, err)
}

func TestLoadConfig_MissingPasswordIsError(t *testing.T) {
	_, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(map[string]string{
		"RESTIC_REPOSITORY": "/srv/repo",
	}))
	assert.Error(t, err)
}

func TestLoadConfig_ReadsKeepDaily(t *testing.T) {
	base := map[string]string{"RESTIC_REPOSITORY": "/srv/repo", "RESTIC_PASSWORD": "pw"}
	cfg, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(base))
	require.NoError(t, err)
	assert.Equal(t, 0, cfg.KeepDaily, "unset keeps every snapshot")

	base["PANEL_BACKUP_KEEP_DAILY"] = "14"
	cfg, err = LoadConfig("postgres://u:p@h/paneldb", envFunc(base))
	require.NoError(t, err)
	assert.Equal(t, 14, cfg.KeepDaily)
}

func TestLoadConfig_RejectsInvalidKeepDaily(t *testing.T) {
	for _, v := range []string{"-1", "seven", "1.5", " 14"} {
		_, err := LoadConfig("postgres://u:p@h/paneldb", envFunc(map[string]string{
			"RESTIC_REPOSITORY":       "/srv/repo",
			"RESTIC_PASSWORD":         "pw",
			"PANEL_BACKUP_KEEP_DAILY": v,
		}))
		assert.Error(t, err, "PANEL_BACKUP_KEEP_DAILY=%q", v)
	}
}
