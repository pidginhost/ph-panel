package account

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeConnectionExtraConfigForwardsFileManagerTLSSettings(t *testing.T) {
	credentials := map[string]interface{}{"protocol": "ftp"}

	err := mergeConnectionExtraConfig(credentials, "file-manager", json.RawMessage(`{"tls":true,"insecure_tls":false}`))

	require.NoError(t, err)
	assert.Equal(t, true, credentials["tls"])
	assert.Equal(t, false, credentials["insecure_tls"])
}

func TestMergeConnectionExtraConfigDoesNotExposeSettingsToOtherApps(t *testing.T) {
	credentials := map[string]interface{}{"protocol": "mysql"}

	err := mergeConnectionExtraConfig(credentials, "db-manager", json.RawMessage(`{"tls":true}`))

	require.NoError(t, err)
	assert.NotContains(t, credentials, "tls")
}

func TestMergeConnectionExtraConfigRejectsMalformedFileManagerConfig(t *testing.T) {
	credentials := map[string]interface{}{"protocol": "ftp"}

	err := mergeConnectionExtraConfig(credentials, "file-manager", json.RawMessage(`[]`))

	require.Error(t, err)
	assert.NotContains(t, credentials, "tls")
}
