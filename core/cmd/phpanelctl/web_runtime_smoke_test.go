package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWebRuntimeSmokeDefaultPathPassesValidation(t *testing.T) {
	// Dependency loading is the first step after argument validation.
	t.Setenv("ENCRYPTION_KEY", "")
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--url", "http://127.0.0.1",
	})
	require.EqualError(t, err, "ENCRYPTION_KEY is required")
}
