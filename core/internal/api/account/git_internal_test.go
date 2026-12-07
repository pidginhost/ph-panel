package account

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The agent clones only over https. A git:// URL gets an error that says
// so, before anything is stored or sent to the node.
func TestCreateGitRepositoryRefusesGitProtocolURL(t *testing.T) {
	h := &Handler{applyPusher: &service.ApplyChangePusher{}}
	body := `{"name":"site","repo_path":"repositories/site","clone_url":"git://example.com/r.git"}`
	rec := httptest.NewRecorder()
	h.CreateGitRepository(rec, httptest.NewRequest(http.MethodPost, "/git/repositories", bytes.NewBufferString(body)))

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	var resp struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "git_clone_url_https_required", resp.Error)
}

func TestRespondGitFailureRedactsURLs(t *testing.T) {
	// A tenant can edit origin on disk. URL parsing fails before the agent's
	// userinfo check and includes the original URL in its error.
	// Built at run time: the URL is invalid on purpose (staticcheck SA1007).
	_, parseErr := url.Parse(fmt.Sprintf("https://user:private-password@%s:bad/repo.git", "example.com"))
	require.Error(t, parseErr)
	for _, tt := range []struct {
		name, message, want string
	}{
		{"empty", "", ""},
		{"validation", "branch name must not start with '-'", "branch name must not start with '-'"},
		{"git stderr", "fatal: repository 'https://example.com/r.git/' not found", "fatal: repository '[redacted URL]' not found"},
		{"malformed origin", "invalid clone url: " + parseErr.Error(), `invalid clone url: parse "[redacted URL]": invalid port ":bad" after host`},
		{"query and fragment", "fatal: unable to access 'https://example.com/r.git?token=private-token#private-fragment': HTTP 403", "fatal: unable to access '[redacted URL]': HTTP 403"},
		{"multiple URLs", "redirect HTTPS://private-token@example.com/a to https://example.com/private-token", "redirect [redacted URL] to [redacted URL]"},
	} {
		for _, code := range []string{"git_create_failed", "git_pull_failed", "git_deploy_failed", "git_delete_failed"} {
			t.Run(tt.name+"/"+code, func(t *testing.T) {
				var logs bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
				accountID := uuid.New()
				rec := httptest.NewRecorder()
				respondGitFailure(rec, httptest.NewRequest(http.MethodPost, "/git/repositories", nil), accountID, code, tt.message)

				assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
				assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
				var body map[string]string
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assert.Equal(t, code, body["error"])
				assert.Equal(t, tt.want, body["detail"])
				if tt.want == "" {
					assert.NotContains(t, body, "detail")
				}
				var entry map[string]any
				require.NoError(t, json.Unmarshal(logs.Bytes(), &entry))
				assert.Equal(t, "WARN", entry["level"])
				assert.Equal(t, code, entry["code"])
				assert.Equal(t, accountID.String(), entry["account_id"])
				assert.Equal(t, tt.want, entry["message"])
				assert.NotContains(t, rec.Body.String(), "private-")
				assert.NotContains(t, logs.String(), "private-")
			})
		}
	}
}
