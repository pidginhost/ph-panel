package desktop

import (
	"fmt"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// LogEntry represents a single log entry.
type LogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// LogService captures Go logs and emits them to the frontend.
// Only active in dev mode.
type LogService struct {
	mu      sync.Mutex
	entries []LogEntry
	devMode bool
}

// NewLogService creates a new LogService.
func NewLogService(devMode bool) *LogService {
	return &LogService{devMode: devMode}
}

// IsDevMode returns whether dev mode is active.
func (s *LogService) IsDevMode() bool {
	return s.devMode
}

// GetEntries returns all captured log entries.
func (s *LogService) GetEntries() []LogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]LogEntry, len(s.entries))
	copy(result, s.entries)
	return result
}

// ClearEntries removes all log entries.
func (s *LogService) ClearEntries() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = nil
}

// Info logs an info-level message.
func (s *LogService) Info(msg string) {
	s.addEntry("info", msg)
}

// Error logs an error-level message.
func (s *LogService) Error(msg string) {
	s.addEntry("error", msg)
}

// Debug logs a debug-level message.
func (s *LogService) Debug(msg string) {
	s.addEntry("debug", msg)
}

func (s *LogService) addEntry(level, message string) {
	entry := LogEntry{
		Time:    time.Now().Format("15:04:05.000"),
		Level:   level,
		Message: message,
	}

	s.mu.Lock()
	s.entries = append(s.entries, entry)
	// Keep max 1000 entries
	if len(s.entries) > 1000 {
		s.entries = s.entries[len(s.entries)-1000:]
	}
	s.mu.Unlock()

	emit("log:entry", entry)
}

// emit sends an event to the frontend. Without a Wails application, as in
// tests, there is no frontend and the event is dropped.
func emit(name string, data any) {
	if app := application.Get(); app != nil {
		app.Event.Emit(name, data)
	}
}

// Writer returns an io.Writer that logs to this service with the given prefix.
func (s *LogService) Writer(prefix string) *prefixWriter {
	return &prefixWriter{svc: s, prefix: prefix}
}

type prefixWriter struct {
	svc    *LogService
	prefix string
}

func (w *prefixWriter) Write(p []byte) (n int, err error) {
	msg := string(p)
	if len(msg) > 0 && msg[len(msg)-1] == '\n' {
		msg = msg[:len(msg)-1]
	}
	w.svc.addEntry("info", fmt.Sprintf("[%s] %s", w.prefix, msg))
	return len(p), nil
}
