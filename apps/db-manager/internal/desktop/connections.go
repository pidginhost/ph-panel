package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
)

// Connection represents a saved database connection configuration.
type Connection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Driver   string `json:"driver"` // "mysql", "postgresql", "sqlite"
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Database string `json:"database,omitempty"`  // default database
	SSLMode  string `json:"ssl_mode,omitempty"`  // PostgreSQL: disable, require, verify-full
	FilePath string `json:"file_path,omitempty"` // SQLite file path
	LastUsed string `json:"last_used"`
}

// errNoEncryptionKey is returned when the store has no key to encrypt with.
// Saved connections carry database passwords, so a locked store is read-only
// rather than a store that writes them in the clear.
var errNoEncryptionKey = errors.New("connection store is locked: no encryption key available")

// ConnectionService manages saved connections persisted to disk.
type ConnectionService struct {
	mu       sync.RWMutex
	filePath string
	encKey   []byte
	keyErr   error
	conns    []Connection
}

func NewConnectionService() *ConnectionService {
	home, _ := os.UserHomeDir()
	return &ConnectionService{
		filePath: filepath.Join(home, ".phpanel", "db-manager", "connections.enc"),
	}
}

// ServiceStartup reads the encryption key and loads saved connections.
func (s *ConnectionService) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	// A keychain that will not hand over a key (headless Linux with no secret
	// service, a locked login keyring) leaves the store read-only. The
	// alternative -- writing database passwords as plaintext into a file named
	// connections.enc -- is a silent downgrade the user never sees.
	s.encKey, s.keyErr = getOrCreateEncryptionKey()
	s.load()
	return nil
}

func (s *ConnectionService) ListConnections() []Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Connection, len(s.conns))
	copy(result, s.conns)
	return result
}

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
	a, err := adapterFromConnection(conn)
	if err != nil {
		return err
	}
	defer a.Close() //nolint:errcheck
	return a.Ping(context.Background())
}

// adapterFromConnection creates a DatabaseAdapter from a Connection.
func adapterFromConnection(conn Connection) (adapter.DatabaseAdapter, error) {
	switch conn.Driver {
	case "mysql":
		return adapter.NewMySQLAdapter(adapter.MySQLConfig{
			Host:     conn.Host,
			Port:     conn.Port,
			Username: conn.Username,
			Password: conn.Password,
		})
	case "postgresql":
		return adapter.NewPostgresAdapter(adapter.PostgresConfig{
			Host:     conn.Host,
			Port:     conn.Port,
			Username: conn.Username,
			Password: conn.Password,
			SSLMode:  conn.SSLMode,
		})
	case "sqlite":
		return adapter.NewSQLiteAdapter(conn.FilePath)
	default:
		return nil, fmt.Errorf("unsupported driver: %s", conn.Driver)
	}
}

func (s *ConnectionService) load() {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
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
