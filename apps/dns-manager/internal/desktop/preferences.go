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

// Preferences holds user preferences for the DNS manager.
type Preferences struct {
	ConfirmBeforeDelete bool   `json:"confirm_before_delete"`
	DefaultTTL          int    `json:"default_ttl"`
	Theme               string `json:"theme"`
	SidebarWidth        int    `json:"sidebar_width"`
}

func DefaultPreferences() Preferences {
	return Preferences{
		ConfirmBeforeDelete: true,
		DefaultTTL:          3600,
		Theme:               "auto",
		SidebarWidth:        240,
	}
}

// PreferenceService manages user preferences persisted to disk.
type PreferenceService struct {
	mu       sync.RWMutex
	filePath string
	prefs    Preferences
}

func NewPreferenceService() *PreferenceService {
	home, _ := os.UserHomeDir()
	return &PreferenceService{
		filePath: filepath.Join(home, ".phpanel", "dns-manager", "preferences.json"),
		prefs:    DefaultPreferences(),
	}
}

// ServiceStartup loads preferences from disk.
func (s *PreferenceService) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	s.load()
	return nil
}

func (s *PreferenceService) GetPreferences() Preferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.prefs
}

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

func (s *PreferenceService) UpdatePreference(key string, value interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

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
