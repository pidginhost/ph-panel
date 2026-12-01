package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Preferences holds user preferences for the file manager.
type Preferences struct {
	DefaultView           string `json:"default_view"`
	SortBy                string `json:"sort_by"`
	SortOrder             string `json:"sort_order"`
	ShowHiddenFiles       bool   `json:"show_hidden_files"`
	EditorFontSize        int    `json:"editor_font_size"`
	EditorWordWrap        bool   `json:"editor_word_wrap"`
	EditorTheme           string `json:"editor_theme"`
	ConfirmBeforeDelete   bool   `json:"confirm_before_delete"`
	DefaultCompressFormat string `json:"default_compress_format"`
}

// DefaultPreferences returns sensible defaults.
func DefaultPreferences() Preferences {
	return Preferences{
		DefaultView:           "list",
		SortBy:                "name",
		SortOrder:             "asc",
		ShowHiddenFiles:       false,
		EditorFontSize:        14,
		EditorWordWrap:        true,
		EditorTheme:           "auto",
		ConfirmBeforeDelete:   true,
		DefaultCompressFormat: "zip",
	}
}

// PreferenceService manages user preferences persisted to disk.
type PreferenceService struct {
	mu       sync.RWMutex
	filePath string
	prefs    Preferences
}

// NewPreferenceService creates a new PreferenceService.
// Preferences are stored at ~/.phpanel/file-manager/preferences.json.
func NewPreferenceService() *PreferenceService {
	home, _ := os.UserHomeDir()
	return &PreferenceService{
		filePath: filepath.Join(home, ".phpanel", "file-manager", "preferences.json"),
		prefs:    DefaultPreferences(),
	}
}

// ServiceStartup loads preferences from disk.
func (s *PreferenceService) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	s.load()
	return nil
}

// GetPreferences returns the current preferences.
func (s *PreferenceService) GetPreferences() Preferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.prefs
}

// SetPreferences updates and persists preferences.
func (s *PreferenceService) SetPreferences(prefs Preferences) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.prefs
	s.prefs = prefs
	if err := s.save(); err != nil {
		s.prefs = previous
		return err
	}
	return nil
}

// UpdatePreference updates a single preference field and persists.
func (s *PreferenceService) UpdatePreference(key string, value interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Marshal to map, update, unmarshal back
	data, err := json.Marshal(s.prefs)
	if err != nil {
		return fmt.Errorf("encode preferences: %w", err)
	}
	m := map[string]interface{}{}
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("decode preferences: %w", err)
	}
	if _, ok := m[key]; !ok {
		return fmt.Errorf("unknown preference: %s", key)
	}
	m[key] = value
	data, err = json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode preference %s: %w", key, err)
	}
	// Decode into a copy so a rejected value leaves the live preferences
	// untouched rather than half-applied.
	updated := s.prefs
	if err := json.Unmarshal(data, &updated); err != nil {
		return fmt.Errorf("apply preference %s: %w", key, err)
	}
	previous := s.prefs
	s.prefs = updated
	if err := s.save(); err != nil {
		s.prefs = previous
		return err
	}
	return nil
}

func (s *PreferenceService) load() {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return
	}
	// Decode into a copy: a hand-edited file with one wrong-typed value would
	// otherwise land every field before it and leave the rest at their old
	// values, giving the user a silently mixed configuration. All or nothing.
	loaded := DefaultPreferences()
	if err := json.Unmarshal(data, &loaded); err != nil {
		return
	}
	s.prefs = loaded
}

func (s *PreferenceService) save() error {
	if err := ensurePrivateDir(filepath.Dir(s.filePath)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.prefs, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(s.filePath, data)
}
