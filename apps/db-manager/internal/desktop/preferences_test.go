package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Preferences live next to the credential store in the user's home, so they
// get the same private permissions rather than a world-readable 0644.
func TestSavePreferencesUsesPrivatePermissions(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "nested", "preferences.json"), prefs: DefaultPreferences()}

	require.NoError(t, s.SetPreferences(DefaultPreferences()))

	file, err := os.Stat(s.filePath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), file.Mode().Perm())

	parent, err := os.Stat(filepath.Dir(s.filePath))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), parent.Mode().Perm())
}

// A hand-edited file with a wrong-typed value must leave the defaults intact.
// Decoding straight into the live struct half-applies it: everything before
// the bad field lands, everything after keeps its old value, and the user gets
// a silently mixed configuration.
func TestLoadKeepsDefaultsOnCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preferences.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"editor_font_size": 99, "default_page_size": "lots"}`), 0o600))

	s := &PreferenceService{filePath: path, prefs: DefaultPreferences()}
	s.load()

	assert.Equal(t, DefaultPreferences(), s.GetPreferences())
}

func TestUpdatePreferenceKeepsOtherValues(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "preferences.json"), prefs: DefaultPreferences()}

	require.NoError(t, s.UpdatePreference("editor_font_size", 22))

	got := s.GetPreferences()
	assert.Equal(t, 22, got.EditorFontSize)
	assert.Equal(t, DefaultPreferences().DefaultPageSize, got.DefaultPageSize)
	assert.Equal(t, DefaultPreferences().EditorTheme, got.EditorTheme)
}

// A rejected value must not land partially: the live preferences stay as they
// were and the caller is told the update failed.
func TestUpdatePreferenceRejectsWrongType(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "preferences.json"), prefs: DefaultPreferences()}

	err := s.UpdatePreference("editor_font_size", "big")

	require.Error(t, err)
	assert.Equal(t, DefaultPreferences(), s.GetPreferences())
}

func TestUpdatePreferenceRejectsUnknownKey(t *testing.T) {
	s := &PreferenceService{filePath: filepath.Join(t.TempDir(), "preferences.json"), prefs: DefaultPreferences()}

	err := s.UpdatePreference("typo", true)

	require.Error(t, err)
	assert.Equal(t, DefaultPreferences(), s.GetPreferences())
}

func TestSetPreferencesRollsBackMemoryOnPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	s := &PreferenceService{filePath: filepath.Join(blocker, "preferences.json"), prefs: DefaultPreferences()}
	updated := DefaultPreferences()
	updated.EditorFontSize = 22

	err := s.SetPreferences(updated)

	require.Error(t, err)
	assert.Equal(t, DefaultPreferences(), s.GetPreferences())
}
