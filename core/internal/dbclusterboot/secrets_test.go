package dbclusterboot

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPatroniSecrets(t *testing.T) {
	s, err := NewPatroniSecrets()
	require.NoError(t, err)

	assert.Equal(t, "replicator", s.ReplicationUsername)
	assert.Equal(t, "patroni", s.RestUsername)
	assert.NotEmpty(t, s.SuperuserPassword)
	assert.NotEmpty(t, s.ReplicationPassword)
	assert.NotEmpty(t, s.RestPassword)

	// Passwords are distinct and fresh on each mint.
	assert.NotEqual(t, s.SuperuserPassword, s.ReplicationPassword)
	assert.NotEqual(t, s.SuperuserPassword, s.RestPassword)

	other, err := NewPatroniSecrets()
	require.NoError(t, err)
	assert.NotEqual(t, s.SuperuserPassword, other.SuperuserPassword)
}

func TestNewKeepalivedSecrets(t *testing.T) {
	s, err := NewKeepalivedSecrets()
	require.NoError(t, err)
	assert.NotEmpty(t, s.AuthPass)
	// keepalived truncates VRRP PASS auth to 8 bytes; use the whole limit.
	assert.Len(t, s.AuthPass, 8)

	// Fresh on each mint.
	other, err := NewKeepalivedSecrets()
	require.NoError(t, err)
	assert.NotEqual(t, s.AuthPass, other.AuthPass)
}
