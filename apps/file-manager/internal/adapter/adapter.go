package adapter

import (
	"context"
	"io"
	"os"
	"time"
)

// FileInfo represents metadata about a file or directory.
type FileInfo struct {
	Name     string      `json:"name"`
	Path     string      `json:"path"`
	Size     int64       `json:"size"`
	Mode     os.FileMode `json:"mode"`
	ModTime  time.Time   `json:"mod_time"`
	IsDir    bool        `json:"is_dir"`
	MimeType string      `json:"mime_type"`
}

// ListOptions controls directory listing behavior.
type ListOptions struct {
	ShowHidden bool
	Offset     int // skip first N entries (0 = start from beginning)
	Limit      int // max entries to return (0 = no limit, return all)
}

// ListResult contains a paginated directory listing.
type ListResult struct {
	Files []FileInfo `json:"files"`
	Total int        `json:"total"` // total entries in directory (before pagination)
}

// StorageAdapter defines the interface for all file operations.
// Implementations include local filesystem, SFTP, FTP, WebDAV, cPanel, and S3.
type StorageAdapter interface {
	// List returns all contents of a directory. For large directories, use ListPage.
	List(ctx context.Context, path string, showHidden bool) ([]FileInfo, error)

	// ListPage returns a paginated slice of a directory listing.
	ListPage(ctx context.Context, path string, opts ListOptions) (*ListResult, error)

	// Stat returns metadata for a single file or directory.
	Stat(ctx context.Context, path string) (*FileInfo, error)

	// Read opens a file for reading. The caller must close the returned reader.
	Read(ctx context.Context, path string) (io.ReadCloser, error)

	// Write creates or overwrites a file with the contents from the reader.
	Write(ctx context.Context, path string, r io.Reader, mode os.FileMode) error

	// Mkdir creates a directory and any necessary parents.
	Mkdir(ctx context.Context, path string, mode os.FileMode) error

	// Delete removes a file or directory recursively.
	Delete(ctx context.Context, path string) error

	// Move moves a file or directory from src to dst.
	Move(ctx context.Context, src, dst string) error

	// Copy copies a file or directory from src to dst.
	Copy(ctx context.Context, src, dst string) error

	// Rename renames a file or directory within the same parent.
	Rename(ctx context.Context, oldPath, newName string) error

	// Chmod changes the permission mode of a file or directory.
	Chmod(ctx context.Context, path string, mode os.FileMode) error

	// Compress creates an archive from the given paths.
	// Supported formats: "zip", "tar.gz".
	Compress(ctx context.Context, paths []string, destPath string, format string) error

	// Extract extracts an archive to the given destination directory.
	Extract(ctx context.Context, archivePath, destDir string) error

	// Search finds files matching a pattern under the given base path.
	Search(ctx context.Context, basePath, pattern string) ([]FileInfo, error)
}

// Closeable is an optional interface that adapters may implement
// for cleanup of connections or resources.
type Closeable interface {
	Close() error
}

// PaginateFiles applies offset/limit to a pre-fetched file list.
// Used by adapters that don't support server-side pagination.
func PaginateFiles(files []FileInfo, opts ListOptions) *ListResult {
	total := len(files)
	if opts.Offset > 0 {
		if opts.Offset >= total {
			return &ListResult{Files: nil, Total: total}
		}
		files = files[opts.Offset:]
	}
	if opts.Limit > 0 && len(files) > opts.Limit {
		files = files[:opts.Limit]
	}
	return &ListResult{Files: files, Total: total}
}

// DirUsageEntry is one immediate child in a directory disk-usage
// breakdown. Directories report their whole recursive subtree size.
type DirUsageEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

// DirectoryUsager is an optional capability: a du-style, one-level
// disk-usage breakdown of a directory. Only the agent-backed adapter
// implements it; desktop adapters (local/ftp/webdav/cpanel) do not, and
// the API layer returns 501 for those.
type DirectoryUsager interface {
	DirectoryUsage(ctx context.Context, path string) ([]DirUsageEntry, error)
}
