package adapter

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/studio-b12/gowebdav"
)

// WebDAVAdapter implements StorageAdapter over a WebDAV connection.
type WebDAVAdapter struct {
	client       *gowebdav.Client
	createClient *gowebdav.Client
	rootPath     string
}

// WebDAVConfig holds connection parameters for a WebDAV server.
type WebDAVConfig struct {
	URL      string // e.g. "https://cloud.example.com/remote.php/dav/files/user"
	Username string
	Password string
	RootPath string // path prefix within the WebDAV server
}

// NewWebDAVAdapter connects to a WebDAV server and returns an adapter.
func NewWebDAVAdapter(cfg WebDAVConfig) (*WebDAVAdapter, error) {
	client := gowebdav.NewClient(cfg.URL, cfg.Username, cfg.Password)
	if err := client.Connect(); err != nil {
		return nil, fmt.Errorf("webdav connect: %w", err)
	}

	root := cfg.RootPath
	if root == "" {
		root = "/"
	}
	root = path.Clean(root)

	// Headers belong to the client. A conditional PUT must never change
	// concurrent editor saves on the normal client.
	createClient := gowebdav.NewClient(cfg.URL, cfg.Username, cfg.Password)
	createClient.SetInterceptor(func(method string, req *http.Request) {
		if method == http.MethodPut {
			req.Header.Set("If-None-Match", "*")
		}
	})
	return &WebDAVAdapter{client: client, createClient: createClient, rootPath: root}, nil
}

// Close is a no-op for WebDAV (HTTP-based, no persistent connection).
func (a *WebDAVAdapter) Close() error {
	return nil
}

func (a *WebDAVAdapter) resolve(p string) (string, error) {
	cleaned := path.Clean(p)
	var abs string
	if path.IsAbs(cleaned) {
		abs = cleaned
	} else {
		abs = path.Join(a.rootPath, cleaned)
	}
	abs = path.Clean(abs)
	// When root is "/", all absolute paths are valid
	if a.rootPath == "/" {
		return abs, nil
	}
	if abs != a.rootPath && !strings.HasPrefix(abs, a.rootPath+"/") {
		return "", fmt.Errorf("path outside root: %s", p)
	}
	return abs, nil
}

func (a *WebDAVAdapter) relPath(abs string) string {
	rel := strings.TrimPrefix(abs, a.rootPath)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return "."
	}
	return rel
}

func (a *WebDAVAdapter) List(_ context.Context, dirPath string, showHidden bool) ([]FileInfo, error) {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return nil, err
	}
	entries, err := a.client.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("webdav list %s: %w", abs, err)
	}

	var files []FileInfo
	for _, e := range entries {
		if !showHidden && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		fullPath := path.Join(abs, e.Name())
		files = append(files, FileInfo{
			Name:     e.Name(),
			Path:     a.relPath(fullPath),
			Size:     e.Size(),
			Mode:     e.Mode(),
			ModTime:  e.ModTime(),
			IsDir:    e.IsDir(),
			MimeType: detectMIME(e.Name(), e.IsDir()),
		})
	}
	return files, nil
}

func (a *WebDAVAdapter) ListPage(ctx context.Context, path string, opts ListOptions) (*ListResult, error) {
	files, err := a.List(ctx, path, opts.ShowHidden)
	if err != nil {
		return nil, err
	}
	return PaginateFiles(files, opts), nil
}

func (a *WebDAVAdapter) Stat(_ context.Context, filePath string) (*FileInfo, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}
	info, err := a.client.Stat(abs)
	if err != nil {
		// Fallback: some WebDAV servers return non-207 for PROPFIND on dirs.
		// Try listing the parent and finding the entry there.
		dir := path.Dir(abs)
		base := path.Base(abs)
		entries, listErr := a.client.ReadDir(dir)
		if listErr != nil {
			return nil, fmt.Errorf("webdav stat %s: %w", abs, err)
		}
		for _, e := range entries {
			if e.Name() == base {
				return &FileInfo{
					Name:     e.Name(),
					Path:     a.relPath(abs),
					Size:     e.Size(),
					Mode:     e.Mode(),
					ModTime:  e.ModTime(),
					IsDir:    e.IsDir(),
					MimeType: detectMIME(e.Name(), e.IsDir()),
				}, nil
			}
		}
		return nil, fmt.Errorf("webdav stat: %s not found", filePath)
	}
	name := info.Name()
	if name == "" {
		name = path.Base(abs)
	}
	return &FileInfo{
		Name:     name,
		Path:     a.relPath(abs),
		Size:     info.Size(),
		Mode:     info.Mode(),
		ModTime:  info.ModTime(),
		IsDir:    info.IsDir(),
		MimeType: detectMIME(name, info.IsDir()),
	}, nil
}

func (a *WebDAVAdapter) Read(_ context.Context, filePath string) (io.ReadCloser, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}
	data, err := a.client.Read(abs)
	if err != nil {
		return nil, fmt.Errorf("webdav read %s: %w", abs, err)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func webDAVChangeError(err error) error {
	if gowebdav.IsErrCode(err, http.StatusPreconditionFailed) {
		return ErrExists
	}
	return err
}

func (a *WebDAVAdapter) Write(_ context.Context, filePath string, r io.Reader, _ os.FileMode) error {
	return a.write(a.client, filePath, r)
}

func (a *WebDAVAdapter) write(client *gowebdav.Client, filePath string, r io.Reader) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	// Ensure parent exists
	dir := path.Dir(abs)
	if err := a.mkdirAll(dir); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return client.Write(abs, data, 0o644)
}

func (a *WebDAVAdapter) Mkdir(_ context.Context, dirPath string, _ os.FileMode) error {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return err
	}
	return a.mkdirAll(abs)
}

func (a *WebDAVAdapter) mkdirAll(abs string) error {
	err := a.client.MkdirAll(abs, 0o755)
	if err != nil {
		// Ignore "already exists" errors — MkdirAll should be idempotent
		if _, statErr := a.client.Stat(abs); statErr == nil {
			return nil
		}
		return err
	}
	return nil
}

func (a *WebDAVAdapter) Delete(_ context.Context, filePath string) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	if abs == a.rootPath {
		return errors.New("cannot delete root directory")
	}
	// WebDAV DELETE on a collection is recursive by default.
	// Some servers need a trailing slash for collection deletes.
	err = a.client.RemoveAll(abs)
	if err != nil {
		return err
	}
	// If RemoveAll didn't work on a directory, try with trailing slash
	if _, statErr := a.client.Stat(abs); statErr == nil {
		return a.client.RemoveAll(abs + "/")
	}
	return nil
}

func (a *WebDAVAdapter) Move(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}
	if err := a.mkdirAll(path.Dir(absDst)); err != nil {
		return err
	}
	return webDAVChangeError(a.client.Rename(absSrc, absDst, false))
}

func (a *WebDAVAdapter) Copy(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}
	if err := a.mkdirAll(path.Dir(absDst)); err != nil {
		return err
	}
	return webDAVChangeError(a.client.Copy(absSrc, absDst, false))
}

func (a *WebDAVAdapter) Rename(_ context.Context, filePath, newName string) error {
	if err := validateRemoteName(newName); err != nil {
		return err
	}
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	newAbs, err := a.resolve(path.Join(path.Dir(abs), newName))
	if err != nil {
		return err
	}
	return webDAVChangeError(a.client.Rename(abs, newAbs, false))
}

func (a *WebDAVAdapter) Chmod(_ context.Context, _ string, _ os.FileMode) error {
	return fmt.Errorf("chmod not supported over WebDAV")
}

func (a *WebDAVAdapter) Compress(ctx context.Context, paths []string, destPath, format string) error {
	absDest, err := a.resolve(destPath)
	if err != nil {
		return err
	}

	var absPaths []string
	for _, p := range paths {
		abs, err := a.resolve(p)
		if err != nil {
			return err
		}
		absPaths = append(absPaths, abs)
	}

	var buf bytes.Buffer
	switch format {
	case "zip":
		if err := a.compressZip(ctx, absPaths, &buf); err != nil {
			return err
		}
	case "tar.gz":
		if err := a.compressTarGz(ctx, absPaths, &buf); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}

	return a.client.Write(absDest, buf.Bytes(), 0o644)
}

func (a *WebDAVAdapter) compressZip(_ context.Context, absPaths []string, buf *bytes.Buffer) error {
	w := zip.NewWriter(buf)
	defer w.Close() //nolint:errcheck

	for _, abs := range absPaths {
		baseDir := path.Dir(abs)
		if err := a.walk(abs, func(entryPath string, info os.FileInfo) error {
			relPath := strings.TrimPrefix(entryPath, baseDir+"/")
			if relPath == "" {
				relPath = path.Base(entryPath)
			}
			if info.IsDir() {
				_, err := w.Create(relPath + "/")
				return err
			}
			fw, err := w.Create(relPath)
			if err != nil {
				return err
			}
			data, err := a.client.Read(entryPath)
			if err != nil {
				return err
			}
			_, err = fw.Write(data)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (a *WebDAVAdapter) compressTarGz(_ context.Context, absPaths []string, buf *bytes.Buffer) error {
	gw := gzip.NewWriter(buf)
	defer gw.Close() //nolint:errcheck
	tw := tar.NewWriter(gw)
	defer tw.Close() //nolint:errcheck

	for _, abs := range absPaths {
		baseDir := path.Dir(abs)
		if err := a.walk(abs, func(entryPath string, info os.FileInfo) error {
			relPath := strings.TrimPrefix(entryPath, baseDir+"/")
			if relPath == "" {
				relPath = path.Base(entryPath)
			}
			if info.IsDir() {
				return tw.WriteHeader(&tar.Header{
					Name:     relPath + "/",
					Typeflag: tar.TypeDir,
					Mode:     0o755,
					ModTime:  info.ModTime(),
				})
			}
			data, err := a.client.Read(entryPath)
			if err != nil {
				return err
			}
			header := &tar.Header{
				Name:    relPath,
				Size:    int64(len(data)),
				Mode:    0o644,
				ModTime: info.ModTime(),
			}
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			_, err = tw.Write(data)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (a *WebDAVAdapter) Extract(_ context.Context, archivePath, destDir string) error {
	absArchive, err := a.resolve(archivePath)
	if err != nil {
		return err
	}
	absDest, err := a.resolve(destDir)
	if err != nil {
		return err
	}
	lower := strings.ToLower(archivePath)
	isZip := strings.HasSuffix(lower, ".zip")
	isTarGz := strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
	if !isZip && !isTarGz {
		return fmt.Errorf("unsupported archive format: %s", path.Base(archivePath))
	}

	rc, err := a.client.ReadStream(absArchive)
	if err != nil {
		return err
	}
	data, readErr := readCapped(rc, maxArchiveCompressedBytes)
	closeErr := rc.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}

	if isZip {
		return a.extractZip(data, absDest)
	}
	return a.extractTarGz(data, absDest)
}

func (a *WebDAVAdapter) extractZip(data []byte, absDest string) error {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	var budget archiveBudget
	for _, f := range r.File {
		size, err := declaredSize(f.UncompressedSize64)
		if err != nil {
			return err
		}
		if err := budget.reserve(size); err != nil {
			return fmt.Errorf("archive entry %s: %w", f.Name, err)
		}
		target, err := safeJoinSlash(absDest, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := a.mkdirAll(target); err != nil {
				return err
			}
			continue
		}
		if err := a.mkdirAll(path.Dir(target)); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		entry, err := newExactSizeReader(rc, size)
		if err != nil {
			_ = rc.Close()
			return err
		}
		writeErr := a.client.WriteStreamWithLength(target, entry, size, archiveFileMode(f.Mode(), 0o644))
		if writeErr == nil {
			var probe [1]byte
			_, writeErr = entry.Read(probe[:])
			if writeErr == io.EOF {
				writeErr = nil
			}
		}
		closeErr := rc.Close()
		if writeErr != nil {
			_ = a.client.Remove(target)
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func (a *WebDAVAdapter) extractTarGz(data []byte, absDest string) error {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gr.Close() //nolint:errcheck

	tr := tar.NewReader(gr)
	var budget archiveBudget
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := budget.reserve(header.Size); err != nil {
			return fmt.Errorf("archive entry %s: %w", header.Name, err)
		}
		target, err := safeJoinSlash(absDest, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := a.mkdirAll(target); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := a.mkdirAll(path.Dir(target)); err != nil {
				return err
			}
			entry, err := newExactSizeReader(tr, header.Size)
			if err != nil {
				return err
			}
			if err := a.client.WriteStreamWithLength(target, entry, header.Size, archiveModeFromHeader(header.Mode, 0o644)); err != nil {
				_ = a.client.Remove(target)
				return err
			}
			var probe [1]byte
			if _, err := entry.Read(probe[:]); err != io.EOF {
				_ = a.client.Remove(target)
				if err == nil {
					return fmt.Errorf("archive entry is larger than its declared size")
				}
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry type: %s", header.Name)
		}
	}
	return nil
}

func (a *WebDAVAdapter) Search(_ context.Context, basePath, pattern string) ([]FileInfo, error) {
	abs, err := a.resolve(basePath)
	if err != nil {
		return nil, err
	}
	lowerPattern := strings.ToLower(pattern)
	var results []FileInfo

	a.walk(abs, func(entryPath string, info os.FileInfo) error { //nolint:errcheck
		if strings.Contains(strings.ToLower(info.Name()), lowerPattern) {
			results = append(results, FileInfo{
				Name:     info.Name(),
				Path:     a.relPath(entryPath),
				Size:     info.Size(),
				Mode:     info.Mode(),
				ModTime:  info.ModTime(),
				IsDir:    info.IsDir(),
				MimeType: detectMIME(info.Name(), info.IsDir()),
			})
		}
		return nil
	})
	return results, nil
}

// walk recursively visits all entries under a path.
func (a *WebDAVAdapter) walk(absPath string, fn func(string, os.FileInfo) error) error {
	// Try listing as directory first — avoids Stat issues with some WebDAV servers
	entries, err := a.client.ReadDir(absPath)
	if err == nil {
		// It's a directory
		dirInfo := syntheticDirInfo(path.Base(absPath))
		if err := fn(absPath, dirInfo); err != nil {
			return err
		}
		for _, e := range entries {
			child := path.Join(absPath, e.Name())
			if e.IsDir() {
				if err := a.walk(child, fn); err != nil {
					return err
				}
			} else {
				if err := fn(child, e); err != nil {
					return err
				}
			}
		}
		return nil
	}

	// Not a directory — treat as file via Stat
	fi, err := a.Stat(context.Background(), a.relPath(absPath))
	if err != nil {
		return err
	}
	return fn(absPath, fileInfoToOSInfo(fi))
}

// syntheticDirInfo creates a minimal os.FileInfo for a directory.
type dirFileInfo struct {
	name string
}

func (d dirFileInfo) Name() string       { return d.name }
func (d dirFileInfo) Size() int64        { return 0 }
func (d dirFileInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (d dirFileInfo) ModTime() time.Time { return time.Time{} }
func (d dirFileInfo) IsDir() bool        { return true }
func (d dirFileInfo) Sys() interface{}   { return nil }

func syntheticDirInfo(name string) os.FileInfo { return dirFileInfo{name: name} }

type regFileInfo struct {
	fi *FileInfo
}

func (r regFileInfo) Name() string       { return r.fi.Name }
func (r regFileInfo) Size() int64        { return r.fi.Size }
func (r regFileInfo) Mode() os.FileMode  { return r.fi.Mode }
func (r regFileInfo) ModTime() time.Time { return r.fi.ModTime }
func (r regFileInfo) IsDir() bool        { return r.fi.IsDir }
func (r regFileInfo) Sys() interface{}   { return nil }

func fileInfoToOSInfo(fi *FileInfo) os.FileInfo { return regFileInfo{fi: fi} }
