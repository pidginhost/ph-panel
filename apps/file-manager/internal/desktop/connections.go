package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
)

// Connection represents a saved connection configuration.
type Connection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"` // "local", "sftp", "ftp", "webdav", "s3"
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	RootPath string `json:"root_path"`
	UseTLS   bool   `json:"use_tls"`
	LastUsed string `json:"last_used"`
}

// UnmarshalJSON keeps existing FTP connections on the secure default. The
// use_tls field was added after connection files already existed, so the Go
// zero value would otherwise turn every legacy FTP connection into plaintext.
func (c *Connection) UnmarshalJSON(data []byte) error {
	type connectionJSON Connection
	var decoded connectionJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var optional struct {
		UseTLS *bool `json:"use_tls"`
	}
	if err := json.Unmarshal(data, &optional); err != nil {
		return err
	}
	if decoded.Protocol == "ftp" && optional.UseTLS == nil {
		decoded.UseTLS = true
	}
	*c = Connection(decoded)
	return nil
}

// errNoEncryptionKey is returned when the store has no key to encrypt with.
// Saved connections carry SFTP, FTP and WebDAV passwords, so a locked store is
// read-only rather than a store that writes them in the clear.
var errNoEncryptionKey = errors.New("connection store is locked: no encryption key available")

// ConnectionService manages saved connections persisted to disk.
// Credentials are encrypted at rest using AES-256-GCM with a key stored
// in the OS keychain (macOS Keychain / Windows Credential Manager / Linux Secret Service).
type ConnectionService struct {
	mu       sync.RWMutex
	filePath string
	encKey   []byte
	keyErr   error
	conns    []Connection
}

// NewConnectionService creates a new ConnectionService.
// Connections are stored encrypted at ~/.phpanel/file-manager/connections.enc.
func NewConnectionService() *ConnectionService {
	home, _ := os.UserHomeDir()
	return &ConnectionService{
		filePath: filepath.Join(home, ".phpanel", "file-manager", "connections.enc"),
	}
}

// ServiceStartup initializes encryption and loads connections from disk.
func (s *ConnectionService) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	// A keychain that will not hand over a key (headless Linux with no secret
	// service, a locked login keyring) leaves the store read-only. The
	// alternative -- writing connection passwords as plaintext into a file
	// named connections.enc -- is a silent downgrade the user never sees.
	s.encKey, s.keyErr = getOrCreateEncryptionKey()
	s.load()
	return nil
}

// ListConnections returns all saved connections.
func (s *ConnectionService) ListConnections() []Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Connection, len(s.conns))
	copy(result, s.conns)
	return result
}

// GetConnection returns a single connection by ID.
func (s *ConnectionService) GetConnection(id string) (*Connection, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.conns {
		if c.ID == id {
			return &c, nil
		}
	}
	return nil, fmt.Errorf("connection not found: %s", id)
}

// SaveConnection adds or updates a connection.
func (s *ConnectionService) SaveConnection(conn Connection) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := append([]Connection(nil), s.conns...)

	if conn.ID == "" {
		conn.ID = uuid.New().String()
	}
	conn.LastUsed = time.Now().Format(time.RFC3339)

	found := false
	for i, c := range s.conns {
		if c.ID == conn.ID {
			s.conns[i] = conn
			found = true
			break
		}
	}
	if !found {
		s.conns = append(s.conns, conn)
	}

	if err := s.save(); err != nil {
		s.conns = previous
		return conn, err
	}
	return conn, nil
}

// DeleteConnection removes a connection by ID.
func (s *ConnectionService) DeleteConnection(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i, c := range s.conns {
		if c.ID == id {
			previous := append([]Connection(nil), s.conns...)
			s.conns = append(s.conns[:i], s.conns[i+1:]...)
			if err := s.save(); err != nil {
				s.conns = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("connection not found: %s", id)
}

// TestConnection tests if a connection is reachable.
func (s *ConnectionService) TestConnection(conn Connection) error {
	switch conn.Protocol {
	case "local":
		a, err := adapter.NewLocalAdapter(conn.RootPath)
		if err != nil {
			return fmt.Errorf("path not accessible: %w", err)
		}
		return a.Close()
	case "ftp":
		a, err := adapter.NewFTPAdapter(adapter.FTPConfig{
			Host:     conn.Host,
			Port:     conn.Port,
			Username: conn.Username,
			Password: conn.Password,
			RootPath: conn.RootPath,
			TLS:      conn.UseTLS,
		})
		if err != nil {
			return err
		}
		a.Close() //nolint:errcheck
		return nil
	case "webdav":
		a, err := adapter.NewWebDAVAdapter(adapter.WebDAVConfig{
			URL:      buildWebDAVURL(conn.Host, conn.Port),
			Username: conn.Username,
			Password: conn.Password,
			RootPath: conn.RootPath,
		})
		if err != nil {
			return err
		}
		a.Close() //nolint:errcheck
		return nil
	case "cpanel":
		a, err := adapter.NewCPanelAdapter(adapter.CPanelConfig{
			Host:     conn.Host,
			Port:     conn.Port,
			Username: conn.Username,
			Token:    conn.Password,
			RootPath: conn.RootPath,
		})
		if err != nil {
			return err
		}
		a.Close() //nolint:errcheck
		return nil
	case "sftp", "s3":
		return fmt.Errorf("protocol %q not yet implemented", conn.Protocol)
	default:
		return fmt.Errorf("unknown protocol: %s", conn.Protocol)
	}
}

// BrowseDirectory opens a native directory picker dialog and returns the selected path.
// Returns an empty string if the user cancels.
func (s *ConnectionService) BrowseDirectory() (string, error) {
	app := application.Get()
	dir, err := app.Dialog.OpenFileWithOptions(&application.OpenFileDialogOptions{
		CanChooseDirectories: true,
		Title:                "Select Directory",
		Window:               app.Window.Current(),
	}).PromptForSingleSelection()
	if err != nil {
		return "", err
	}
	return dir, nil
}

// buildWebDAVURL constructs a WebDAV URL from host and port.
// If host already contains a scheme (https://...), uses it directly.
func buildWebDAVURL(host string, port int) string {
	host = strings.TrimRight(host, "/")
	if strings.HasPrefix(host, "https://") || strings.HasPrefix(host, "http://") {
		return host
	}
	proto := "http"
	if port == 443 {
		proto = "https"
	}
	return fmt.Sprintf("%s://%s:%d", proto, host, port)
}

func (s *ConnectionService) load() {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		// Try loading legacy unencrypted file for migration
		s.loadLegacy()
		return
	}

	if len(s.encKey) > 0 {
		plaintext, err := decrypt(data, s.encKey)
		if err != nil {
			// Not ciphertext: a store written before encryption existed.
			// Re-save it encrypted; a failure there leaves the plaintext
			// file in place, which is still the user's only copy.
			var loaded []Connection
			if json.Unmarshal(data, &loaded) == nil {
				s.conns = loaded
				//nolint:errcheck // best-effort upgrade; the loaded connections are usable either way
				s.save()
			}
			return
		}
		data = plaintext
	}
	// A decode failure means the file is ciphertext we have no key for, or it
	// is corrupt. Either way there is nothing to load and nothing the user can
	// act on here; save() is what reports the locked store.
	var loaded []Connection
	if json.Unmarshal(data, &loaded) == nil {
		s.conns = loaded
	}
}

// loadLegacy tries to load the old unencrypted connections.json and migrate it.
func (s *ConnectionService) loadLegacy() {
	legacyPath := filepath.Join(filepath.Dir(s.filePath), "connections.json")
	// #nosec G304 -- fixed name beside the store path this service owns
	data, err := os.ReadFile(legacyPath)
	if err != nil {
		return
	}
	var loaded []Connection
	if json.Unmarshal(data, &loaded) == nil && len(loaded) > 0 {
		s.conns = loaded
		// Migrate: save encrypted and remove old file
		if s.save() == nil {
			os.Remove(legacyPath) //nolint:errcheck
		}
	}
}

func (s *ConnectionService) save() error {
	if len(s.encKey) == 0 {
		if s.keyErr != nil {
			return fmt.Errorf("%w: %w", errNoEncryptionKey, s.keyErr)
		}
		return errNoEncryptionKey
	}
	if err := ensurePrivateDir(filepath.Dir(s.filePath)); err != nil {
		return err
	}
	// #nosec G117 -- the marshaled credentials never leave this function as
	// plaintext: they are AES-256-GCM encrypted below and written 0600
	data, err := json.MarshalIndent(s.conns, "", "  ")
	if err != nil {
		return err
	}

	encrypted, err := encrypt(data, s.encKey)
	if err != nil {
		return fmt.Errorf("encrypt connections: %w", err)
	}

	return writePrivateFile(s.filePath, encrypted)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create private directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect private directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("private directory must be a real directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- this is a directory; 0700 prevents access by other users
		return fmt.Errorf("restrict private directory: %w", err)
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("private file must not be a symbolic link")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect private file: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".phpanel-private-*")
	if err != nil {
		return fmt.Errorf("create private temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("restrict private temporary file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write private temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync private temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close private temporary file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace private file: %w", err)
	}
	return nil
}
