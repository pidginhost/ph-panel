package staticsite

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

func TestReleaseSaysWhatItTakes(t *testing.T) {
	raw, err := json.Marshal(newRelease(&agentv1.SiteRelease{Id: "a"}, "", true))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"stored_bytes":0,"incomplete":false`)
	r := newRelease(&agentv1.SiteRelease{Id: "a", StoredBytes: 7, Incomplete: true}, "", true)
	assert.EqualValues(t, 7, r.StoredBytes)
	assert.True(t, r.Incomplete)
}

// A path is a file name of the customer's, in any bytes, and is cut without
// leaving half a character.
func TestIncompletePathsAreText(t *testing.T) {
	half := make([]byte, 0, 4100)
	for len(half) < 4095 {
		half = append(half, 'a')
	}
	half = append(half, "ăb"...)
	var refused *RefusedError
	require.True(t, errors.As(refusedVersion(&agentv1.SiteError{
		Code: "revision_incomplete", Paths: []string{"\xff.html", string(half)}, Count: 2}), &refused))
	assert.Equal(t, []string{"?.html", string(half[:4095])}, refused.Why.Paths)

	require.True(t, errors.As(refusedVersion(&agentv1.SiteError{Code: "revision_incomplete"}), &refused))
	assert.Equal(t, []string{}, refused.Why.Paths, "never null")
	assert.Zero(t, refused.Why.Count)
}

func TestRevisionDelaysEndAtTenMinutes(t *testing.T) {
	for i := 1; i < len(revisionsDelays); i++ {
		assert.Greater(t, revisionsDelays[i], revisionsDelays[i-1])
	}
	assert.Equal(t, 10*time.Minute, revisionsDelays[len(revisionsDelays)-1])
}
