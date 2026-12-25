package adapter

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/ftp"
)

// FTPAdapter implements StorageAdapter over an FTP connection.
// All operations are serialized with a mutex because FTP uses a single
// control connection that cannot handle concurrent commands.
type FTPAdapter struct {
	mu       sync.Mutex
	client   *ftp.Client
	rootPath string
}

// FTPConfig holds the connection parameters for an FTP server.
type FTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	RootPath string
	// TLS selects explicit FTPS. Without it the connection is plain FTP.
	TLS bool
	// InsecureSkipTLSVerify accepts any server certificate. It exists for
	// hosts with a self-signed certificate and is off by default, because the
	// account password travels on the control channel.
	InsecureSkipTLSVerify bool
	Timeout               time.Duration
	DebugLog              io.Writer // if set, FTP protocol debug output is written here
}

// ftpTLSConfig builds the FTPS client configuration for cfg.
func ftpTLSConfig(cfg FTPConfig) *tls.Config {
	return &tls.Config{
		ServerName: cfg.Host,
		MinVersion: tls.VersionTLS12,
		// #nosec G402 -- off by default; only set when the user opts a single connection out of verification
		InsecureSkipVerify: cfg.InsecureSkipTLSVerify,
	}
}

// NewFTPAdapter connects to an FTP server and returns an adapter.
// With cfg.TLS set it requires FTPS. A failed handshake is never retried in
// cleartext because that would expose the account password to a downgrade.
func NewFTPAdapter(cfg FTPConfig) (*FTPAdapter, error) {
	if cfg.Port == 0 {
		cfg.Port = 21
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 15 * time.Second
	}

	root := cfg.RootPath
	if root == "" {
		root = "/"
	}
	root = path.Clean(root)

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)

	opts := []ftp.Option{
		ftp.WithTimeout(cfg.Timeout),
	}
	if cfg.DebugLog != nil {
		opts = append(opts, ftp.WithLogger(slog.New(slog.NewTextHandler(cfg.DebugLog, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	}

	dialOpts := opts
	protocol := "ftp"
	if cfg.TLS {
		dialOpts = append(append([]ftp.Option{}, opts...), ftp.WithExplicitTLS(ftpTLSConfig(cfg)))
		protocol = "ftps"
	}

	client, err := ftpDialLogin(addr, cfg.Username, cfg.Password, dialOpts)
	if err != nil {
		return nil, fmt.Errorf("%s connect %s: %w", protocol, addr, err)
	}

	return &FTPAdapter{client: client, rootPath: root}, nil
}

// ftpDialLogin is a variable so tests can drive the dial outcomes without a
// live server.
var ftpDialLogin = func(addr, user, pass string, opts []ftp.Option) (*ftp.Client, error) {
	c, err := ftp.Dial(addr, opts...)
	if err != nil {
		return nil, err
	}
	if err := c.Login(user, pass); err != nil {
		c.Quit() //nolint:errcheck
		return nil, err
	}
	return c, nil
}

// Close disconnects from the FTP server.
func (a *FTPAdapter) Close() error {
	return a.client.Quit()
}

func (a *FTPAdapter) resolve(p string) (string, error) {
	cleaned := path.Clean(p)
	var abs string
	if path.IsAbs(cleaned) {
		abs = cleaned
	} else {
		abs = path.Join(a.rootPath, cleaned)
	}
	abs = path.Clean(abs)
	if a.rootPath == "/" {
		return abs, nil
	}
	if abs != a.rootPath && !strings.HasPrefix(abs, a.rootPath+"/") {
		return "", fmt.Errorf("path outside root: %s", p)
	}
	return abs, nil
}

func (a *FTPAdapter) relPath(abs string) string {
	rel := strings.TrimPrefix(abs, a.rootPath)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return "."
	}
	return rel
}

func (a *FTPAdapter) List(_ context.Context, dirPath string, showHidden bool) ([]FileInfo, error) {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	entries, err := a.client.List(abs)
	a.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("ftp list %s: %w", abs, err)
	}

	var files []FileInfo
	for _, e := range entries {
		if e.Name == "." || e.Name == ".." {
			continue
		}
		if !showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		fullPath := path.Join(abs, e.Name)
		isDir := e.Type == "dir"
		files = append(files, FileInfo{
			Name:     e.Name,
			Path:     a.relPath(fullPath),
			Size:     e.Size,
			Mode:     ftpMode(e),
			ModTime:  time.Time{}, // Entry doesn't expose modtime directly
			IsDir:    isDir,
			MimeType: detectMIME(e.Name, isDir),
		})
	}
	return files, nil
}

func (a *FTPAdapter) ListPage(ctx context.Context, path string, opts ListOptions) (*ListResult, error) {
	files, err := a.List(ctx, path, opts.ShowHidden)
	if err != nil {
		return nil, err
	}
	return PaginateFiles(files, opts), nil
}

func (a *FTPAdapter) checkDestination(target string) error {
	abs, err := a.resolve(target)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.client.MLStat(abs); err == nil {
		return ErrExists
	}
	// FTP uses 550 for both missing and inaccessible files. Prefer
	// machine-readable names because LIST collapses repeated spaces.
	dir, name := path.Dir(abs), path.Base(abs)
	if entries, err := a.client.MLList(dir); err == nil {
		for _, entry := range entries {
			if strings.TrimSuffix(entry.Name, "/") == name {
				return ErrExists
			}
		}
		return nil
	}

	// Older servers can omit directories from NLST. Only rely on its
	// spelling when it accounts for every ambiguous LIST entry.
	entries, err := a.client.List(dir)
	if err != nil {
		return fmt.Errorf("ftp list %s: %w", dir, err)
	}
	collapse := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	collapsed := collapse(name)
	matches := 0
	for _, entry := range entries {
		if entry.Name == collapsed {
			matches++
		}
	}
	if matches == 0 {
		return nil
	}
	if !strings.Contains(collapsed, " ") {
		return ErrExists
	}
	names, err := a.client.NameList(dir)
	if err != nil {
		return fmt.Errorf("ftp list names %s: %w", dir, err)
	}
	for _, listed := range names {
		base := path.Base(listed)
		if base == name {
			return ErrExists
		}
		if collapse(base) == collapsed {
			matches--
		}
	}
	if matches != 0 {
		return ErrExists
	}
	return nil
}

func (a *FTPAdapter) Stat(_ context.Context, filePath string) (*FileInfo, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}

	// List parent to find the entry
	dir := path.Dir(abs)
	name := path.Base(abs)
	a.mu.Lock()
	entries, err := a.client.List(dir)
	a.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("ftp stat %s: %w", abs, err)
	}
	for _, e := range entries {
		if e.Name == name {
			isDir := e.Type == "dir"
			return &FileInfo{
				Name:     e.Name,
				Path:     a.relPath(abs),
				Size:     e.Size,
				Mode:     ftpMode(e),
				ModTime:  time.Time{},
				IsDir:    isDir,
				MimeType: detectMIME(e.Name, isDir),
			}, nil
		}
	}
	return nil, fmt.Errorf("ftp stat: %s not found", filePath)
}

func (a *FTPAdapter) Read(_ context.Context, filePath string) (io.ReadCloser, error) {
	abs, err := a.resolve(filePath)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	f, err := a.spoolLocked(abs)
	a.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("ftp read %s: %w", abs, err)
	}
	return f, nil
}

// spooledFile is a downloaded copy of a remote file that removes itself on
// Close.
type spooledFile struct{ *os.File }

func (f spooledFile) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}

// spoolLocked downloads abs into a temporary file. The connection carries one
// transfer at a time, so a read or copy needs the whole file before it can go
// on; keeping it on disk rather than in memory stops one large file from
// exhausting a process that serves every tenant. The caller holds a.mu.
func (a *FTPAdapter) spoolLocked(abs string) (spooledFile, error) {
	return a.downloadLocked(abs, nil)
}

func (a *FTPAdapter) downloadLocked(abs string, limit *archiveSpoolWriter) (spooledFile, error) {
	tmp, err := os.CreateTemp("", "phpanel-ftp-*")
	if err != nil {
		return spooledFile{}, fmt.Errorf("create spool file: %w", err)
	}
	f := spooledFile{tmp}
	var dst io.Writer = f
	if limit != nil {
		limit.dst = f
		dst = limit
	}
	if err := a.client.Retrieve(abs, dst); err != nil {
		return spooledFile{}, errors.Join(err, f.Close())
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return spooledFile{}, errors.Join(err, f.Close())
	}
	return f, nil
}

func (a *FTPAdapter) Write(_ context.Context, filePath string, r io.Reader, _ os.FileMode) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	dir := path.Dir(abs)
	if err := a.mkdirAll(dir); err != nil {
		return fmt.Errorf("ftp mkdir parent: %w", err)
	}
	return a.client.Store(abs, r)
}

func (a *FTPAdapter) Mkdir(_ context.Context, dirPath string, _ os.FileMode) error {
	abs, err := a.resolve(dirPath)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mkdirAll(abs)
}

func (a *FTPAdapter) mkdirAll(abs string) error {
	parts := strings.Split(strings.TrimPrefix(abs, "/"), "/")
	current := "/"
	for _, p := range parts {
		if p == "" {
			continue
		}
		current = path.Join(current, p)
		err := a.client.MakeDir(current)
		if err != nil && !isFTPDirExistsError(err) {
			return err
		}
	}
	return nil
}

func (a *FTPAdapter) Delete(_ context.Context, filePath string) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	if abs == a.rootPath {
		return errors.New("cannot delete root directory")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	err = a.client.Delete(abs)
	if err == nil {
		return nil
	}
	return a.client.RemoveDirRecursive(abs)
}

func (a *FTPAdapter) Move(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.mkdirAll(path.Dir(absDst)); err != nil {
		return err
	}
	return a.client.Rename(absSrc, absDst)
}

func (a *FTPAdapter) Copy(_ context.Context, src, dst string) error {
	absSrc, err := a.resolve(src)
	if err != nil {
		return err
	}
	absDst, err := a.resolve(dst)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Check if source is directory
	entries, err := a.client.List(path.Dir(absSrc))
	if err != nil {
		return err
	}
	isDir := false
	for _, e := range entries {
		if e.Name == path.Base(absSrc) && e.Type == "dir" {
			isDir = true
			break
		}
	}
	if isDir {
		return a.copyDirLocked(absSrc, absDst)
	}
	return a.copyFileLocked(absSrc, absDst)
}

func (a *FTPAdapter) copyFileLocked(absSrc, absDst string) (err error) {
	f, err := a.spoolLocked(absSrc)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := a.mkdirAll(path.Dir(absDst)); err != nil {
		return err
	}
	return a.client.Store(absDst, f)
}

func (a *FTPAdapter) copyDirLocked(absSrc, absDst string) error {
	if err := a.mkdirAll(absDst); err != nil {
		return err
	}
	entries, err := a.client.List(absSrc)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name == "." || e.Name == ".." {
			continue
		}
		srcChild := path.Join(absSrc, e.Name)
		dstChild := path.Join(absDst, e.Name)
		if e.Type == "dir" {
			if err := a.copyDirLocked(srcChild, dstChild); err != nil {
				return err
			}
		} else {
			if err := a.copyFileLocked(srcChild, dstChild); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *FTPAdapter) Rename(_ context.Context, filePath, newName string) error {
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
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client.Rename(abs, newAbs)
}

func (a *FTPAdapter) Chmod(_ context.Context, filePath string, mode os.FileMode) error {
	abs, err := a.resolve(filePath)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client.Chmod(abs, mode)
}

// Limit the temporary file while the transfer is in progress. A directory
// listing can be stale by the time the server sends the file.
type archiveSpoolWriter struct {
	ctx       context.Context
	dst       io.Writer
	remaining int64
}

func (w *archiveSpoolWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > w.remaining {
		return 0, errors.New("archive size limit exceeded")
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// Compress builds the archive in a temporary file, for the reason spoolLocked
// gives, and stores it only when every entry is in it.
func (a *FTPAdapter) Compress(ctx context.Context, paths []string, destPath, format string) (err error) {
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
		if abs == absDest {
			return errors.New("archive destination must not also be a source")
		}
		absPaths = append(absPaths, abs)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	tmp, err := os.CreateTemp("", "phpanel-ftp-*")
	if err != nil {
		return fmt.Errorf("create spool file: %w", err)
	}
	archive := spooledFile{tmp}
	defer func() { err = errors.Join(err, archive.Close()) }()

	dst := &archiveSpoolWriter{ctx: ctx, dst: archive, remaining: maxArchiveCompressedBytes}
	switch format {
	case "zip":
		err = a.compressZip(ctx, absPaths, dst)
	case "tar.gz":
		err = a.compressTarGz(ctx, absPaths, dst)
	default:
		err = fmt.Errorf("unsupported format: %s", format)
	}
	if err != nil {
		return err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.client.Store(absDest, archive)
}

// walkForArchive calls add for every file and directory under absPaths. A
// directory has a name that ends in a slash and no content. Any entry that
// cannot be read stops the walk, so an archive never lacks files silently.
func (a *FTPAdapter) walkForArchive(ctx context.Context, absPaths []string, add func(name string, size int64, content io.Reader) error) error {
	var budget archiveBudget
	for _, abs := range absPaths {
		baseDir := path.Dir(abs)
		if err := a.client.Walk(abs, func(entryPath string, entry *ftp.Entry, err error) error {
			if err = errors.Join(err, ctx.Err()); err != nil {
				return fmt.Errorf("read %s: %w", entryPath, err)
			}
			name := strings.TrimPrefix(strings.TrimPrefix(entryPath, baseDir), "/")
			if name == "" { // the server root has no name of its own
				return nil
			}
			if entry.Type == "dir" {
				if err := budget.reserve(0); err != nil {
					return fmt.Errorf("archive entry %s: %w", name, err)
				}
				return add(name+"/", 0, nil)
			}
			// Reject known oversize files before downloading. Only the
			// actual bytes received count against subsequent entries.
			check := budget
			if err := check.reserve(entry.Size); err != nil {
				return fmt.Errorf("archive entry %s: %w", name, err)
			}
			return a.addSpooled(ctx, entryPath, name, &budget, add)
		}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (a *FTPAdapter) addSpooled(ctx context.Context, abs, name string, budget *archiveBudget, add func(name string, size int64, content io.Reader) error) (err error) {
	limit := min(maxArchiveEntryBytes, maxArchiveExpandedBytes-budget.bytes)
	dst := &archiveSpoolWriter{ctx: ctx, remaining: limit}
	f, err := a.downloadLocked(abs, dst)
	if err != nil {
		return fmt.Errorf("read %s: %w", abs, err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	size := limit - dst.remaining
	if err := budget.reserve(size); err != nil {
		return fmt.Errorf("archive entry %s: %w", name, err)
	}
	return add(name, size, f)
}

func (a *FTPAdapter) compressZip(ctx context.Context, absPaths []string, dst io.Writer) error {
	w := zip.NewWriter(dst)
	err := a.walkForArchive(ctx, absPaths, func(name string, _ int64, content io.Reader) error {
		fw, err := w.Create(name)
		if err != nil || content == nil {
			return err
		}
		_, err = io.Copy(fw, content)
		return err
	})
	return errors.Join(err, w.Close())
}

func (a *FTPAdapter) compressTarGz(ctx context.Context, absPaths []string, dst io.Writer) error {
	gw := gzip.NewWriter(dst)
	tw := tar.NewWriter(gw)
	err := a.walkForArchive(ctx, absPaths, func(name string, size int64, content io.Reader) error {
		if content == nil {
			return tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755})
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0o644}); err != nil {
			return err
		}
		_, err := io.Copy(tw, content)
		return err
	})
	return errors.Join(err, tw.Close(), gw.Close())
}

func (a *FTPAdapter) Extract(_ context.Context, archivePath, destDir string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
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
		return fmt.Errorf("unsupported archive: %s", path.Base(archivePath))
	}
	buf := cappedBuffer{limit: maxArchiveCompressedBytes}
	if err := a.client.Retrieve(absArchive, &buf); err != nil {
		return err
	}
	data := buf.Bytes()

	if isZip {
		return a.extractZip(data, absDest)
	}
	return a.extractTarGz(data, absDest)
}

func (a *FTPAdapter) extractZip(data []byte, dest string) error {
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
		target, err := safeJoinSlash(dest, f.Name)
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
		storeErr := a.client.Store(target, entry)
		closeErr := rc.Close()
		if storeErr != nil {
			_ = a.client.Delete(target)
			return storeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func (a *FTPAdapter) extractTarGz(data []byte, dest string) error {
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
		target, err := safeJoinSlash(dest, header.Name)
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
			if err := a.client.Store(target, entry); err != nil {
				_ = a.client.Delete(target)
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry type: %s", header.Name)
		}
	}
	return nil
}

func (a *FTPAdapter) Search(_ context.Context, basePath, pattern string) ([]FileInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	abs, err := a.resolve(basePath)
	if err != nil {
		return nil, err
	}
	lowerPattern := strings.ToLower(pattern)
	var results []FileInfo

	a.client.Walk(abs, func(entryPath string, entry *ftp.Entry, err error) error { //nolint:errcheck
		if err != nil {
			return nil //nolint:nilerr
		}
		if strings.Contains(strings.ToLower(entry.Name), lowerPattern) {
			isDir := entry.Type == "dir"
			results = append(results, FileInfo{
				Name:     entry.Name,
				Path:     a.relPath(entryPath),
				Size:     entry.Size,
				Mode:     ftpMode(entry),
				IsDir:    isDir,
				MimeType: detectMIME(entry.Name, isDir),
			})
		}
		return nil
	})
	return results, nil
}

func ftpMode(e *ftp.Entry) os.FileMode {
	if e.Type == "dir" {
		return os.ModeDir | 0o755
	}
	return 0o644
}

func isFTPDirExistsError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "550") ||
		strings.Contains(msg, "exists") ||
		strings.Contains(msg, "File exists") ||
		strings.Contains(msg, "already exists") ||
		strings.Contains(msg, "Cannot create")
}
