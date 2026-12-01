package panelbackup

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConfig_ResticEnv_CarriesRepoAndCreds(t *testing.T) {
	cfg := Config{
		ResticRepo:     "s3:https://s3.example.net/panel-backups",
		ResticPassword: "hunter2",
		S3AccessKey:    "AKIA",
		S3SecretKey:    "secret",
		S3Region:       "eu-central",
		S3Endpoint:     "s3.example.net",
	}
	env := cfg.resticEnv()
	assert.Contains(t, env, "RESTIC_REPOSITORY=s3:https://s3.example.net/panel-backups")
	assert.Contains(t, env, "RESTIC_PASSWORD=hunter2")
	assert.Contains(t, env, "AWS_ACCESS_KEY_ID=AKIA")
	assert.Contains(t, env, "AWS_SECRET_ACCESS_KEY=secret")
	assert.Contains(t, env, "AWS_DEFAULT_REGION=eu-central")
	assert.Contains(t, env, "AWS_S3_ENDPOINT=s3.example.net")
}

func TestConfig_ResticEnv_OmitsEmptyRegionAndEndpoint(t *testing.T) {
	cfg := Config{ResticRepo: "/srv/repo", ResticPassword: "pw"}
	env := cfg.resticEnv()
	for _, e := range env {
		assert.NotEqual(t, "AWS_DEFAULT_REGION=", e)
		assert.NotEqual(t, "AWS_S3_ENDPOINT=", e)
	}
}

func TestConfig_Validate(t *testing.T) {
	base := Config{
		DatabaseURL:    "postgres://u:p@h/db",
		ResticRepo:     "/srv/repo",
		ResticPassword: "pw",
	}
	assert.NoError(t, base.Validate())

	missingRepo := base
	missingRepo.ResticRepo = ""
	assert.Error(t, missingRepo.Validate())

	missingPass := base
	missingPass.ResticPassword = ""
	assert.Error(t, missingPass.Validate())

	missingDB := base
	missingDB.DatabaseURL = ""
	assert.Error(t, missingDB.Validate())
}
