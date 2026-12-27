package account

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// A version that is still being made live answers 202, so that a client
// does not take it for live.
func TestStaticSiteReleaseActivateStillRunning(t *testing.T) {
	out := &staticsite.Activated{
		Release: staticsite.Release{ID: "a", Activation: &staticsite.Activation{State: staticsite.ActivationRunning}},
		Notices: []string{}, Running: true,
	}
	rec := httptest.NewRecorder()
	respondActivated(rec, out)
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.JSONEq(t, `{"data":{"id":"a","created_at":"0001-01-01T00:00:00Z","files":0,"bytes":0,"note":"","live":false,
		"previous":false,"stored_bytes":0,"incomplete":false,"activation":{"state":"running"},"notices":[]}}`, rec.Body.String())
	out.Running, out.Activation, out.Live = false, nil, true
	rec = httptest.NewRecorder()
	respondActivated(rec, out)
	require.Equal(t, http.StatusOK, rec.Code)
}
