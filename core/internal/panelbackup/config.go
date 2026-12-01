package panelbackup

import "fmt"

// Config is the operator-supplied panel backup configuration. The
// restic fields mirror the agent's per-node backup settings so the
// panel database lands in the same S3 layout under its own tag; the
// DatabaseURL points pg_dump/pg_restore at the panel's own database.
type Config struct {
	// DatabaseURL is the panel's own postgres DSN (DATABASE_URL).
	DatabaseURL string

	// Restic repository + passphrase. RESTIC_REPOSITORY may be a local
	// path, an sftp target, or an s3: URL; the S3 fields below are only
	// consulted for s3 repositories.
	ResticRepo     string
	ResticPassword string

	S3AccessKey string
	S3SecretKey string
	S3Region    string
	S3Endpoint  string

	// StageRoot is the directory under which dumps are staged before
	// they are handed to restic. Empty defaults to defaultStageRoot.
	StageRoot string

	// KeepDaily is restic's --keep-daily for panel-db snapshots: the
	// newest snapshot of each of the last N days that have one survives
	// ApplyRetention. Zero keeps every snapshot.
	KeepDaily int
}

// Validate checks the fields a backup or restore cannot run without.
func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("panelbackup: DATABASE_URL is required")
	}
	if c.ResticRepo == "" {
		return fmt.Errorf("panelbackup: restic repository is required")
	}
	if c.ResticPassword == "" {
		return fmt.Errorf("panelbackup: restic password is required")
	}
	return nil
}

// resticEnv assembles the environment every restic invocation
// receives. Passing the passphrase and credentials through the
// environment keeps them off the command line where /proc/<pid>/cmdline
// would otherwise expose them. Mirrors the agent runner's contract.
func (c Config) resticEnv() []string {
	env := []string{
		"RESTIC_REPOSITORY=" + c.ResticRepo,
		"RESTIC_PASSWORD=" + c.ResticPassword,
		"AWS_ACCESS_KEY_ID=" + c.S3AccessKey,
		"AWS_SECRET_ACCESS_KEY=" + c.S3SecretKey,
	}
	if c.S3Region != "" {
		env = append(env, "AWS_DEFAULT_REGION="+c.S3Region)
	}
	if c.S3Endpoint != "" {
		env = append(env, "AWS_S3_ENDPOINT="+c.S3Endpoint)
	}
	return env
}
