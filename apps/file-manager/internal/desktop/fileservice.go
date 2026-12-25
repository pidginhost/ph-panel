package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
)

var errNotConnected = errors.New("no active connection")

// FileService exposes file operations to the Wails frontend.
// It starts with no active adapter — the user must select a connection first.
type FileService struct {
	ctx        context.Context
	adapter    adapter.StorageAdapter
	logService *LogService
}

// SetLogService sets the log service for debug output.
func (s *FileService) SetLogService(ls *LogService) {
	s.logService = ls
}

// NewFileService creates a FileService with no active connection.
func NewFileService() *FileService {
	return &FileService{}
}

// IsConnected returns whether the service has an active adapter.
func (s *FileService) IsConnected() bool {
	return s.adapter != nil
}

// ConnectLocal creates a LocalAdapter for the given root path.
func (s *FileService) ConnectLocal(rootPath string) error {
	a, err := adapter.NewLocalAdapter(rootPath)
	if err != nil {
		return err
	}
	s.SetAdapter(a)
	return nil
}

// ConnectFTP creates an FTP adapter with the given parameters.
// When useTLS is set, the explicit FTPS handshake verifies the server
// certificate and never falls back to cleartext.
func (s *FileService) ConnectFTP(host string, port int, username, password, rootPath string, useTLS bool) error {
	cfg := adapter.FTPConfig{
		Host:     host,
		Port:     port,
		Username: username,
		Password: password,
		RootPath: rootPath,
		TLS:      useTLS,
	}
	if s.logService != nil && s.logService.IsDevMode() {
		cfg.DebugLog = &prefixWriter{svc: s.logService, prefix: "FTP"}
	}
	a, err := adapter.NewFTPAdapter(cfg)
	if err != nil {
		return err
	}
	s.SetAdapter(a)
	return nil
}

// ConnectCPanel creates a cPanel UAPI adapter.
func (s *FileService) ConnectCPanel(host string, port int, username, token, rootPath string) error {
	a, err := adapter.NewCPanelAdapter(adapter.CPanelConfig{
		Host:     host,
		Port:     port,
		Username: username,
		Token:    token,
		RootPath: rootPath,
	})
	if err != nil {
		return err
	}
	s.SetAdapter(a)
	return nil
}

// ConnectWebDAV creates a WebDAV adapter with the given parameters.
func (s *FileService) ConnectWebDAV(url, username, password, rootPath string) error {
	a, err := adapter.NewWebDAVAdapter(adapter.WebDAVConfig{
		URL:      url,
		Username: username,
		Password: password,
		RootPath: rootPath,
	})
	if err != nil {
		return err
	}
	s.SetAdapter(a)
	return nil
}

// Disconnect closes the current adapter.
func (s *FileService) Disconnect() {
	if s.adapter != nil {
		if closer, ok := s.adapter.(adapter.Closeable); ok {
			closer.Close() //nolint:errcheck
		}
		s.adapter = nil
	}
}

// ServiceStartup keeps the application context for adapter calls.
func (s *FileService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.ctx = ctx
	return nil
}

// SetAdapter replaces the active storage adapter (used when switching connections).
func (s *FileService) SetAdapter(a adapter.StorageAdapter) {
	if closer, ok := s.adapter.(adapter.Closeable); ok {
		closer.Close() //nolint:errcheck
	}
	s.adapter = a
}

func (s *FileService) ensureConnected() error {
	if s.adapter == nil {
		return errNotConnected
	}
	return nil
}

// ListDirectory returns the contents of a directory.
func (s *FileService) ListDirectory(path string, showHidden bool) ([]adapter.FileInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.List(s.ctx, path, showHidden)
}

// ListDirectoryPage returns a paginated directory listing.
func (s *FileService) ListDirectoryPage(path string, showHidden bool, offset, limit int) (*adapter.ListResult, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListPage(s.ctx, path, adapter.ListOptions{
		ShowHidden: showHidden,
		Offset:     offset,
		Limit:      limit,
	})
}

// GetFileInfo returns metadata for a single file or directory.
func (s *FileService) GetFileInfo(path string) (*adapter.FileInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.Stat(s.ctx, path)
}

// FileContent represents the result of reading a file.
// Text files return Content as a UTF-8 string; binary files return Base64.
type FileContent struct {
	Content  string `json:"content"`
	IsBinary bool   `json:"is_binary"`
	Size     int64  `json:"size"`
}

// ReadFile reads a file and returns its content.
// Text files are returned as UTF-8 strings; binary files as base64.
func (s *FileService) ReadFile(path string) (*FileContent, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	info, err := s.adapter.Stat(s.ctx, path)
	if err != nil {
		return nil, err
	}

	rc, err := s.adapter.Read(s.ctx, path)
	if err != nil {
		return nil, err
	}
	defer rc.Close() //nolint:errcheck

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}

	if utf8.Valid(data) && !containsNullByte(data) {
		return &FileContent{
			Content:  string(data),
			IsBinary: false,
			Size:     info.Size,
		}, nil
	}

	return &FileContent{
		Content:  base64.StdEncoding.EncodeToString(data),
		IsBinary: true,
		Size:     info.Size,
	}, nil
}

// WriteFile writes text content to a file.
func (s *FileService) WriteFile(path string, content string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Write(s.ctx, path, strings.NewReader(content), 0o644)
}

// WriteBinaryFile writes base64-encoded binary content to a file.
func (s *FileService) WriteBinaryFile(path string, base64Content string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	data, err := base64.StdEncoding.DecodeString(base64Content)
	if err != nil {
		return err
	}
	return s.adapter.Write(s.ctx, path, bytes.NewReader(data), 0o644)
}

// CreateDirectory creates a new directory.
func (s *FileService) CreateDirectory(path string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Mkdir(s.ctx, path, 0o755)
}

// CreateFile creates an empty file.
func (s *FileService) CreateFile(path string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	if err := adapter.RequireFree(s.ctx, s.adapter, path); err != nil {
		return err
	}
	return s.adapter.Write(s.ctx, path, strings.NewReader(""), 0o644)
}

// Delete removes a file or directory.
func (s *FileService) Delete(path string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Delete(s.ctx, path)
}

// DeleteBulk removes multiple files or directories.
func (s *FileService) DeleteBulk(paths []string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	for _, p := range paths {
		if err := s.adapter.Delete(s.ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// Move moves a file or directory from src to dst.
func (s *FileService) Move(src, dst string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return adapter.MoveToFree(s.ctx, s.adapter, src, dst)
}

// MoveFiles moves multiple files or directories into a destination directory.
func (s *FileService) MoveFiles(srcPaths []string, destDir string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	for _, src := range srcPaths {
		name := filepath.Base(src)
		dst := destDir + "/" + name
		if err := adapter.MoveToFree(s.ctx, s.adapter, src, dst); err != nil {
			return fmt.Errorf("move %s: %w", name, err)
		}
	}
	return nil
}

// Copy copies a file or directory from src to dst.
func (s *FileService) Copy(src, dst string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	if err := adapter.RequireFree(s.ctx, s.adapter, dst); err != nil {
		return err
	}
	return s.adapter.Copy(s.ctx, src, dst)
}

// Rename renames a file or directory.
func (s *FileService) Rename(path, newName string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	if err := adapter.RequireFree(s.ctx, s.adapter, filepath.Join(filepath.Dir(path), newName)); err != nil {
		return err
	}
	return s.adapter.Rename(s.ctx, path, newName)
}

// Chmod changes the permission mode of a file.
func (s *FileService) Chmod(path string, mode uint32) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Chmod(s.ctx, path, os.FileMode(mode))
}

// Compress creates an archive from the given paths.
func (s *FileService) Compress(paths []string, destPath, format string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Compress(s.ctx, paths, destPath, format)
}

// Extract extracts an archive to the given destination.
func (s *FileService) Extract(archivePath, destDir string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.Extract(s.ctx, archivePath, destDir)
}

// Search finds files matching a pattern.
func (s *FileService) Search(basePath, pattern string) ([]adapter.FileInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.Search(s.ctx, basePath, pattern)
}

// ImportFiles copies files or directories from local OS paths into the adapter destination.
func (s *FileService) ImportFiles(srcPaths []string, destDir string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	for _, src := range srcPaths {
		info, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("cannot access %s: %w", filepath.Base(src), err)
		}
		if info.IsDir() {
			if err := s.importDir(src, destDir); err != nil {
				return err
			}
		} else {
			if err := s.importFile(src, destDir+"/"+filepath.Base(src)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *FileService) importFile(srcPath, destPath string) error {
	// #nosec G304 -- srcPath comes from the desktop file dialog, i.e. a file the user picked
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return s.adapter.Write(s.ctx, destPath, f, info.Mode())
}

func (s *FileService) importDir(srcDir, destParent string) error {
	dirName := filepath.Base(srcDir)
	destDir := destParent + "/" + dirName

	info, err := os.Stat(srcDir)
	if err != nil {
		return err
	}
	if err := s.adapter.Mkdir(s.ctx, destDir, info.Mode()); err != nil {
		return err
	}

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		srcPath := filepath.Join(srcDir, entry.Name())
		if entry.IsDir() {
			if err := s.importDir(srcPath, destDir); err != nil {
				return err
			}
		} else {
			if err := s.importFile(srcPath, destDir+"/"+entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func containsNullByte(data []byte) bool {
	for _, b := range data {
		if b == 0 {
			return true
		}
	}
	return false
}
