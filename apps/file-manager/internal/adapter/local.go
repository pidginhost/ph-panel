package adapter

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// LocalAdapter implements StorageAdapter using the local filesystem.
type LocalAdapter struct {
	rootPath string
	root     *os.Root
}

// NewLocalAdapter creates a new LocalAdapter rooted at the given path.
// All operations are confined to this root directory. A filesystem root is
// refused, directly or through a symlink, because it confines nothing.
func NewLocalAdapter(rootPath string) (*LocalAdapter, error) {
	if rootPath == "" {
		return nil, errors.New("root path is required")
	}
	absRoot, err := filepath.Abs(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve root path: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve root path symlinks: %w", err)
	}
	filesystemRoot, err := os.Stat(filepath.VolumeName(realRoot) + string(filepath.Separator))
	if err != nil {
		return nil, fmt.Errorf("stat filesystem root: %w", err)
	}
	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return nil, fmt.Errorf("open root path: %w", err)
	}
	info, err := root.Stat(".")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stat opened root: %w", err), root.Close())
	}
	// Check the opened directory, not the earlier symlink resolution: the
	// pathname can be replaced between validation and opening it.
	if os.SameFile(info, filesystemRoot) {
		return nil, errors.Join(fmt.Errorf("root path %s is the filesystem root", absRoot), root.Close())
	}
	return &LocalAdapter{rootPath: absRoot, root: root}, nil
}

// Close releases the directory handle pinned for the lifetime of the adapter.
func (a *LocalAdapter) Close() error {
	return a.root.Close()
}

// resolve converts a relative path to an absolute path under the root,
// preventing path traversal attacks.
func (a *LocalAdapter) resolve(path string) (string, error) {
	cleaned := filepath.Clean(path)
	abs := cleaned
	if !filepath.IsAbs(cleaned) {
		abs = filepath.Join(a.rootPath, cleaned)
	}
	abs = filepath.Clean(abs)
	root := filepath.Clean(a.rootPath)
	// The separator is what makes this a containment test. Without it
	// "/home/user2/secret" passes as being under "/home/user".
	if abs != root && !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return "", fmt.Errorf("path outside root: %s", path)
	}
	if err := a.validateExistingPath(abs); err != nil {
		return "", fmt.Errorf("path outside root: %s: %w", path, err)
	}
	return abs, nil
}

// validateExistingPath asks os.Root to resolve the deepest existing path
// component. This catches symlinks that point outside root; a lexical prefix
// check alone cannot see them.
func (a *LocalAdapter) validateExistingPath(abs string) error {
	rel, err := filepath.Rel(a.rootPath, abs)
	if err != nil {
		return err
	}
	for {
		if _, err := a.root.Stat(rel); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(rel)
		if parent == rel {
			return os.ErrNotExist
		}
		rel = parent
	}
}

func (a *LocalAdapter) relativePath(path string) (string, error) {
	abs, err := a.resolve(path)
	if err != nil {
		return "", err
	}
	return filepath.Rel(a.rootPath, abs)
}

func (a *LocalAdapter) List(_ context.Context, path string, showHidden bool) ([]FileInfo, error) {
	relPath, err := a.relativePath(path)
	if err != nil {
		return nil, err
	}

	entries, err := fs.ReadDir(a.root.FS(), filepath.ToSlash(relPath))
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	var files []FileInfo
	for _, entry := range entries {
		if !showHidden && strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, FileInfo{
			Name:     entry.Name(),
			Path:     filepath.Join(relPath, entry.Name()),
			Size:     info.Size(),
			Mode:     info.Mode(),
			ModTime:  info.ModTime(),
			IsDir:    entry.IsDir(),
			MimeType: detectMIME(entry.Name(), entry.IsDir()),
		})
	}
	return files, nil
}

func (a *LocalAdapter) ListPage(ctx context.Context, path string, opts ListOptions) (*ListResult, error) {
	files, err := a.List(ctx, path, opts.ShowHidden)
	if err != nil {
		return nil, err
	}
	return PaginateFiles(files, opts), nil
}

func (a *LocalAdapter) Stat(_ context.Context, path string) (*FileInfo, error) {
	relPath, err := a.relativePath(path)
	if err != nil {
		return nil, err
	}
	info, err := a.root.Stat(relPath)
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	name := filepath.Base(filepath.Join(a.rootPath, relPath))
	return &FileInfo{
		Name:     name,
		Path:     relPath,
		Size:     info.Size(),
		Mode:     info.Mode(),
		ModTime:  info.ModTime(),
		IsDir:    info.IsDir(),
		MimeType: detectMIME(name, info.IsDir()),
	}, nil
}

func (a *LocalAdapter) Read(_ context.Context, path string) (io.ReadCloser, error) {
	relPath, err := a.relativePath(path)
	if err != nil {
		return nil, err
	}
	f, err := a.root.Open(relPath)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}
	return f, nil
}

func (a *LocalAdapter) Write(_ context.Context, path string, r io.Reader, mode os.FileMode) error {
	return a.write(path, r, mode, os.O_TRUNC)
}

func (a *LocalAdapter) write(path string, r io.Reader, mode os.FileMode, flag int) error {
	relPath, err := a.relativePath(path)
	if err != nil {
		return err
	}
	if err := a.root.MkdirAll(filepath.Dir(relPath), 0o755); err != nil { // #nosec G301 -- the file manager works in the user's own tree; forcing 0700 would undo sharing they set up
		return fmt.Errorf("create parent dirs: %w", err)
	}
	f, err := a.root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|flag, mode)
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	_, copyErr := io.Copy(f, r)
	if err := errors.Join(copyErr, f.Close()); err != nil {
		return fmt.Errorf("write file: %w", err)
	}
	return nil
}

func (a *LocalAdapter) Mkdir(_ context.Context, path string, mode os.FileMode) error {
	relPath, err := a.relativePath(path)
	if err != nil {
		return err
	}
	return a.root.MkdirAll(relPath, mode)
}

func (a *LocalAdapter) Delete(_ context.Context, path string) error {
	relPath, err := a.relativePath(path)
	if err != nil {
		return err
	}
	if relPath == "." {
		return errors.New("cannot delete root directory")
	}
	return a.root.RemoveAll(relPath)
}

func (a *LocalAdapter) Move(_ context.Context, src, dst string) error {
	srcName, err := a.relativePath(src)
	if err != nil {
		return err
	}
	dstName, err := a.relativePath(dst)
	if err != nil {
		return err
	}
	root := a.root
	if err := root.MkdirAll(filepath.Dir(dstName), 0o755); err != nil { // #nosec G301 -- the file manager works in the user's own tree
		return fmt.Errorf("create destination parent: %w", err)
	}
	if err := root.Rename(srcName, dstName); err != nil {
		if !errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("rename: %w", err)
		}
		if err := copyPathRoot(root, srcName, dstName); err != nil {
			return fmt.Errorf("cross-device move copy: %w", err)
		}
		if err := root.RemoveAll(srcName); err != nil {
			return fmt.Errorf("remove moved source: %w", err)
		}
	}
	return nil
}

func (a *LocalAdapter) Copy(_ context.Context, src, dst string) error {
	srcName, err := a.relativePath(src)
	if err != nil {
		return err
	}
	dstName, err := a.relativePath(dst)
	if err != nil {
		return err
	}
	if pathWithin(srcName, dstName) {
		return errors.New("copy destination must not be the source or its descendant")
	}
	root := a.root
	if err := root.MkdirAll(filepath.Dir(dstName), 0o755); err != nil { // #nosec G301 -- the file manager works in the user's own tree
		return fmt.Errorf("create destination parent: %w", err)
	}
	return copyPathRoot(root, srcName, dstName)
}

func (a *LocalAdapter) Rename(_ context.Context, path, newName string) error {
	relPath, err := a.relativePath(path)
	if err != nil {
		return err
	}
	if newName == "" || newName == "." || newName == ".." || filepath.Base(newName) != newName {
		return errors.New("new name must be a single path component")
	}
	newPath, err := a.relativePath(filepath.Join(filepath.Dir(relPath), newName))
	if err != nil {
		return err
	}
	return a.root.Rename(relPath, newPath)
}

func (a *LocalAdapter) Chmod(_ context.Context, path string, mode os.FileMode) error {
	relPath, err := a.relativePath(path)
	if err != nil {
		return err
	}
	return a.root.Chmod(relPath, mode)
}

func (a *LocalAdapter) Compress(_ context.Context, paths []string, destPath, format string) error {
	destName, err := a.relativePath(destPath)
	if err != nil {
		return err
	}

	var pathNames []string
	for _, p := range paths {
		name, err := a.relativePath(p)
		if err != nil {
			return err
		}
		if name == destName {
			return errors.New("archive destination must not also be a source")
		}
		pathNames = append(pathNames, name)
	}
	root := a.root

	switch format {
	case "zip":
		return compressZip(root, pathNames, destName)
	case "tar.gz":
		return compressTarGz(root, pathNames, destName)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

func (a *LocalAdapter) Extract(_ context.Context, archivePath, destDir string) error {
	archiveName, err := a.relativePath(archivePath)
	if err != nil {
		return err
	}
	destName, err := a.relativePath(destDir)
	if err != nil {
		return err
	}
	lower := strings.ToLower(archiveName)
	isZip := strings.HasSuffix(lower, ".zip")
	isTarGz := strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
	if !isZip && !isTarGz {
		return fmt.Errorf("unsupported archive format: %s", filepath.Base(archivePath))
	}
	root := a.root
	if err := root.MkdirAll(destName, 0o755); err != nil { // #nosec G301 -- extracting into the user's own tree
		return fmt.Errorf("create extraction destination: %w", err)
	}
	archive, err := root.Open(archiveName)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer archive.Close() //nolint:errcheck
	destRoot, err := root.OpenRoot(destName)
	if err != nil {
		return fmt.Errorf("open extraction destination: %w", err)
	}
	defer destRoot.Close() //nolint:errcheck

	if isZip {
		return extractZip(archive, destRoot)
	}
	return extractTarGz(archive, destRoot)
}

func (a *LocalAdapter) Search(_ context.Context, basePath, pattern string) ([]FileInfo, error) {
	relBase, err := a.relativePath(basePath)
	if err != nil {
		return nil, err
	}

	lowerPattern := strings.ToLower(pattern)
	var results []FileInfo

	err = fs.WalkDir(a.root.FS(), filepath.ToSlash(relBase), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // skip inaccessible paths
		}
		name := filepath.Base(filepath.Join(a.rootPath, filepath.FromSlash(path)))
		if strings.Contains(strings.ToLower(name), lowerPattern) {
			info, err := entry.Info()
			if err != nil {
				return nil //nolint:nilerr // skip entries removed during traversal
			}
			results = append(results, FileInfo{
				Name:     name,
				Path:     filepath.FromSlash(path),
				Size:     info.Size(),
				Mode:     info.Mode(),
				ModTime:  info.ModTime(),
				IsDir:    info.IsDir(),
				MimeType: detectMIME(name, info.IsDir()),
			})
		}
		return nil
	})
	return results, err
}

// detectMIME returns a MIME type based on file extension.
func detectMIME(name string, isDir bool) string {
	if isDir {
		return "inode/directory"
	}
	ext := strings.ToLower(filepath.Ext(name))
	// Common types not always in http.DetectContentType
	mimeMap := map[string]string{
		".go":   "text/x-go",
		".ts":   "text/typescript",
		".tsx":  "text/typescript",
		".js":   "text/javascript",
		".jsx":  "text/javascript",
		".json": "application/json",
		".yaml": "text/yaml",
		".yml":  "text/yaml",
		".toml": "text/toml",
		".md":   "text/markdown",
		".sql":  "text/x-sql",
		".sh":   "text/x-shellscript",
		".py":   "text/x-python",
		".rb":   "text/x-ruby",
		".rs":   "text/x-rust",
		".java": "text/x-java",
		".c":    "text/x-c",
		".cpp":  "text/x-c++",
		".h":    "text/x-c",
		".css":  "text/css",
		".html": "text/html",
		".xml":  "text/xml",
		".svg":  "image/svg+xml",
		".png":  "image/png",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".gif":  "image/gif",
		".webp": "image/webp",
		".ico":  "image/x-icon",
		".pdf":  "application/pdf",
		".zip":  "application/zip",
		".gz":   "application/gzip",
		".tar":  "application/x-tar",
		".env":  "text/plain",
		".ini":  "text/plain",
		".conf": "text/plain",
		".log":  "text/plain",
		".txt":  "text/plain",
		".csv":  "text/csv",
	}
	if mime, ok := mimeMap[ext]; ok {
		return mime
	}
	return "application/octet-stream"
}

// copyPathRoot recursively copies within root and rejects symbolic links and
// special files rather than following them beyond the selected tree.
func copyPathRoot(root *os.Root, src, dst string) error {
	info, err := root.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("copy source contains a symbolic link: %s", src)
	}
	if info.IsDir() {
		return copyDirRoot(root, src, dst, info.Mode())
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("copy source has an unsupported file type: %s", src)
	}
	return copyFileRoot(root, src, dst, info.Mode())
}

func copyFileRoot(root *os.Root, src, dst string, mode os.FileMode) error {
	in, err := root.Open(src)
	if err != nil {
		return err
	}
	out, err := root.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode.Perm())
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			err = ErrExists
		}
		return errors.Join(err, in.Close())
	}
	_, copyErr := io.Copy(out, in)
	readCloseErr := in.Close()
	writeCloseErr := out.Close()
	if copyErr != nil {
		_ = root.Remove(dst)
		return copyErr
	}
	if readCloseErr != nil {
		_ = root.Remove(dst)
		return readCloseErr
	}
	if writeCloseErr != nil {
		_ = root.Remove(dst)
		return writeCloseErr
	}
	return nil
}

func copyDirRoot(root *os.Root, src, dst string, mode os.FileMode) error {
	if err := root.Mkdir(dst, mode.Perm()); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
		return err
	}
	dir, err := root.Open(src)
	if err != nil {
		return err
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())
		if err := copyPathRoot(root, srcPath, dstPath); err != nil {
			return err
		}
	}
	return nil
}

func pathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func compressZip(root *os.Root, paths []string, destPath string) error {
	if err := root.MkdirAll(filepath.Dir(destPath), 0o755); err != nil { // #nosec G301 -- the file manager works in the user's own tree
		return err
	}
	f, err := root.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	w := zip.NewWriter(f)
	fail := func(err error) error {
		_ = w.Close()
		_ = f.Close()
		_ = root.Remove(destPath)
		return err
	}
	destFSPath := filepath.ToSlash(destPath)

	for _, p := range paths {
		walkRoot := filepath.ToSlash(p)
		baseDir := filepath.ToSlash(filepath.Dir(p))
		err := fs.WalkDir(root.FS(), walkRoot, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == destFSPath {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("archive source contains a symbolic link: %s", path)
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("archive source has an unsupported file type: %s", path)
			}
			relPath, err := filepath.Rel(baseDir, path)
			if err != nil {
				return fmt.Errorf("resolve zip entry path: %w", err)
			}
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(relPath)
			if info.IsDir() {
				header.Name += "/"
			} else {
				header.Method = zip.Deflate
			}
			fw, err := w.CreateHeader(header)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(fw, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		})
		if err != nil {
			return fail(err)
		}
	}
	if err := w.Close(); err != nil {
		_ = f.Close()
		_ = root.Remove(destPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(destPath)
		return err
	}
	return nil
}

func compressTarGz(root *os.Root, paths []string, destPath string) error {
	if err := root.MkdirAll(filepath.Dir(destPath), 0o755); err != nil { // #nosec G301 -- the file manager works in the user's own tree
		return err
	}
	f, err := root.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	fail := func(err error) error {
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
		_ = root.Remove(destPath)
		return err
	}
	destFSPath := filepath.ToSlash(destPath)

	for _, p := range paths {
		walkRoot := filepath.ToSlash(p)
		baseDir := filepath.ToSlash(filepath.Dir(p))
		err := fs.WalkDir(root.FS(), walkRoot, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == destFSPath {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("archive source contains a symbolic link: %s", path)
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("archive source has an unsupported file type: %s", path)
			}
			relPath, err := filepath.Rel(baseDir, path)
			if err != nil {
				return fmt.Errorf("resolve tar entry path: %w", err)
			}
			header, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(relPath)
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		})
		if err != nil {
			return fail(err)
		}
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		_ = f.Close()
		_ = root.Remove(destPath)
		return err
	}
	if err := gw.Close(); err != nil {
		_ = f.Close()
		_ = root.Remove(destPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(destPath)
		return err
	}
	return nil
}

func extractZip(archive *os.File, root *os.Root) error {
	info, err := archive.Stat()
	if err != nil {
		return err
	}
	r, err := zip.NewReader(archive, info.Size())
	if err != nil {
		return err
	}
	destDir := root.Name()
	var budget archiveBudget

	for _, f := range r.File {
		size, err := declaredSize(f.UncompressedSize64)
		if err != nil {
			return err
		}
		if err := budget.reserve(size); err != nil {
			return fmt.Errorf("archive entry %s: %w", f.Name, err)
		}
		target, err := safeJoinFS(destDir, f.Name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(destDir, target)
		if err != nil {
			return fmt.Errorf("resolve archive entry %s: %w", f.Name, err)
		}
		if f.FileInfo().IsDir() {
			// #nosec G301 -- extracting into the user's own tree; forcing 0700 would undo sharing they set up
			if err := root.MkdirAll(rel, archiveFileMode(f.Mode(), 0o755)); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil { // #nosec G301 -- see above
			return err
		}
		out, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, archiveFileMode(f.Mode(), 0o644))
		if err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			out.Close() //nolint:errcheck
			return err
		}
		// #nosec G110 -- archiveBudget caps the declared size and copyBounded enforces it
		copyErr := copyBounded(out, rc, size)
		readCloseErr := rc.Close()
		writeCloseErr := out.Close()
		if copyErr != nil {
			_ = root.Remove(rel)
			return copyErr
		}
		if readCloseErr != nil {
			return readCloseErr
		}
		if writeCloseErr != nil {
			return writeCloseErr
		}
	}
	return nil
}

func extractTarGz(archive *os.File, root *os.Root) error {
	gr, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gr.Close() //nolint:errcheck
	destDir := root.Name()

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
		target, err := safeJoinFS(destDir, header.Name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(destDir, target)
		if err != nil {
			return fmt.Errorf("resolve archive entry %s: %w", header.Name, err)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			// #nosec G301 -- extracting into the user's own tree; forcing 0700 would undo sharing they set up
			if err := root.MkdirAll(rel, archiveModeFromHeader(header.Mode, 0o755)); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil { // #nosec G301 -- see above
				return err
			}
			out, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, archiveModeFromHeader(header.Mode, 0o644))
			if err != nil {
				return err
			}
			// #nosec G110 -- archiveBudget caps the declared size and copyBounded enforces it
			if err := copyBounded(out, tr, header.Size); err != nil {
				_ = out.Close()
				_ = root.Remove(rel)
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry type: %s", header.Name)
		}
	}
	return nil
}
