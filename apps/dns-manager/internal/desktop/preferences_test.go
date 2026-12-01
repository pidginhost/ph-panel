package desktop

import (
	"os"
	"path/filepath"
	"testing"
)

// Preferences live next to the credential store in the user's home, so they
// get the same private permissions rather than a world-readable 0644.
func TestSavePreferencesUsesPrivatePermissions(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "nested", "preferences.json"), prefs: DefaultPreferences()}

	if err := s.SetPreferences(DefaultPreferences()); err != nil {
		t.Fatal(err)
	}

	file, err := os.Stat(s.filePath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := file.Mode().Perm(); perm != 0o600 {
		t.Fatalf("preferences file mode = %v, want 0600", perm)
	}

	parent, err := os.Stat(filepath.Dir(s.filePath))
	if err != nil {
		t.Fatal(err)
	}
	if perm := parent.Mode().Perm(); perm != 0o700 {
		t.Fatalf("preferences directory mode = %v, want 0700", perm)
	}
}

// A hand-edited file with a wrong-typed value must leave the defaults intact.
// Decoding straight into the live struct half-applies it: everything before
// the bad field lands, everything after keeps its old value, and the user gets
// a silently mixed configuration.
func TestLoadKeepsDefaultsOnCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preferences.json")
	if err := os.WriteFile(path, []byte(`{"default_ttl": 60, "sidebar_width": "wide"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &PreferenceService{filePath: path, prefs: DefaultPreferences()}
	s.load()

	if got := s.GetPreferences(); got != DefaultPreferences() {
		t.Fatalf("corrupt file half-applied: %+v", got)
	}
}

func TestUpdatePreferenceKeepsOtherValues(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "preferences.json"), prefs: DefaultPreferences()}

	if err := s.UpdatePreference("default_ttl", 60); err != nil {
		t.Fatal(err)
	}

	got := s.GetPreferences()
	if got.DefaultTTL != 60 {
		t.Fatalf("DefaultTTL = %d, want 60", got.DefaultTTL)
	}
	if got.Theme != DefaultPreferences().Theme || got.SidebarWidth != DefaultPreferences().SidebarWidth {
		t.Fatalf("unrelated preferences changed: %+v", got)
	}
}

// A rejected value must not land partially: the live preferences stay as they
// were and the caller is told the update failed.
func TestUpdatePreferenceRejectsWrongType(t *testing.T) {
	dir := t.TempDir()
	s := &PreferenceService{filePath: filepath.Join(dir, "preferences.json"), prefs: DefaultPreferences()}

	if err := s.UpdatePreference("sidebar_width", "wide"); err == nil {
		t.Fatal("UpdatePreference must reject a wrong-typed value")
	}
	if got := s.GetPreferences(); got != DefaultPreferences() {
		t.Fatalf("rejected update still landed: %+v", got)
	}
}

func TestUpdatePreferenceRejectsUnknownKey(t *testing.T) {
	s := &PreferenceService{filePath: filepath.Join(t.TempDir(), "preferences.json"), prefs: DefaultPreferences()}

	if err := s.UpdatePreference("typo", true); err == nil {
		t.Fatal("UpdatePreference must reject an unknown key")
	}
	if got := s.GetPreferences(); got != DefaultPreferences() {
		t.Fatalf("unknown update changed preferences: %+v", got)
	}
}

func TestSetPreferencesRollsBackMemoryOnPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &PreferenceService{filePath: filepath.Join(blocker, "preferences.json"), prefs: DefaultPreferences()}
	updated := DefaultPreferences()
	updated.DefaultTTL = 60

	if err := s.SetPreferences(updated); err == nil {
		t.Fatal("SetPreferences must report the persistence failure")
	}
	if got := s.GetPreferences(); got != DefaultPreferences() {
		t.Fatalf("failed save changed in-memory preferences: %+v", got)
	}
}
