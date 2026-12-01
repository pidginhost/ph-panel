package dbclusterboot

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

const (
	// Fixed role usernames; only the passwords are secret.
	replicationUsername = "replicator"
	restUsername        = "patroni"
	secretPasswordBytes = 24
)

// PatroniSecrets are the cluster-wide PostgreSQL + Patroni REST credentials the
// panel mints once, seals into db_clusters.credentials_enc alongside the etcd
// PKI, and distributes to the bootstrap primary. Usernames are fixed; only the
// passwords are random.
type PatroniSecrets struct {
	SuperuserPassword   string `json:"superuser_password"`
	ReplicationUsername string `json:"replication_username"`
	ReplicationPassword string `json:"replication_password"`
	RestUsername        string `json:"rest_username"`
	RestPassword        string `json:"rest_password"`
}

// NewPatroniSecrets mints a fresh set of PostgreSQL + Patroni REST credentials.
func NewPatroniSecrets() (*PatroniSecrets, error) {
	super, err := randomPassword()
	if err != nil {
		return nil, fmt.Errorf("mint superuser password: %w", err)
	}
	repl, err := randomPassword()
	if err != nil {
		return nil, fmt.Errorf("mint replication password: %w", err)
	}
	rest, err := randomPassword()
	if err != nil {
		return nil, fmt.Errorf("mint rest password: %w", err)
	}
	return &PatroniSecrets{
		SuperuserPassword:   super,
		ReplicationUsername: replicationUsername,
		ReplicationPassword: repl,
		RestUsername:        restUsername,
		RestPassword:        rest,
	}, nil
}

func randomPassword() (string, error) {
	b := make([]byte, secretPasswordBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// keepalivedAuthPassBytes is 6 raw bytes -> 8 base64 chars; keepalived
// truncates VRRP PASS authentication to 8 bytes, so a longer secret buys
// nothing.
const keepalivedAuthPassBytes = 6

// KeepalivedSecrets is the cluster's VRRP authentication secret (F4). The panel
// mints it once, seals it alongside the etcd PKI + Patroni credentials, and
// pushes it to every member's keepalived config.
type KeepalivedSecrets struct {
	AuthPass string `json:"auth_pass"`
}

// NewKeepalivedSecrets mints a fresh VRRP auth pass (8 base64 chars).
func NewKeepalivedSecrets() (*KeepalivedSecrets, error) {
	b := make([]byte, keepalivedAuthPassBytes)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("mint keepalived auth pass: %w", err)
	}
	return &KeepalivedSecrets{AuthPass: base64.StdEncoding.EncodeToString(b)}, nil
}
