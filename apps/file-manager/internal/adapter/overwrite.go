package adapter

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/studio-b12/gowebdav"
)

// ErrExists reports a new name that another file or folder already has.
var ErrExists = errors.New("an item with this name already exists")

// RequireFree checks a single name where possible. Write and search access
// to a directory need not grant permission to list its contents.
func RequireFree(ctx context.Context, a StorageAdapter, target string) error {
	target = path.Clean(filepath.ToSlash(target))
	parent := path.Dir(target)
	if parent == target {
		return ErrExists
	}
	switch backend := a.(type) {
	case *LocalAdapter:
		rel, err := backend.relativePath(target)
		if err != nil {
			return err
		}
		// A dangling link also occupies the name.
		_, err = backend.root.Lstat(rel)
		if err == nil {
			return ErrExists
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	case *WebDAVAdapter:
		abs, err := backend.resolve(target)
		if err != nil {
			return err
		}
		_, err = backend.client.Stat(abs)
		if err == nil {
			return ErrExists
		}
		if gowebdav.IsErrNotFound(err) {
			return nil
		}
		// Some servers support PROPFIND only on the parent collection.
	}
	if err := checkDestination(ctx, a, parent, path.Base(target)); err != nil {
		if errors.Is(err, ErrExists) || errors.Is(err, ErrPanelUnauthorized) || ctx.Err() != nil {
			return err
		}
		// An absent parent is allowed. An existing but unreadable parent
		// gives no evidence that the target is free.
		if parentErr := RequireFree(ctx, a, parent); !errors.Is(parentErr, ErrExists) {
			return parentErr
		}
		return err
	}
	return nil
}

func checkDestination(ctx context.Context, a StorageAdapter, parent, name string) error {
	if ftp, ok := a.(*FTPAdapter); ok {
		return ftp.checkDestination(path.Join(parent, name))
	}
	check := func(entries []FileInfo) error {
		for _, entry := range entries {
			if strings.TrimSuffix(entry.Name, "/") == name {
				return ErrExists
			}
		}
		return nil
	}
	agent, ok := a.(*AgentAdapter)
	if !ok {
		entries, err := a.List(ctx, parent, true)
		if err != nil {
			return err
		}
		return check(entries)
	}
	// The panel returns the total only for explicit pagination.
	opts := ListOptions{ShowHidden: true, Limit: 500}
	for {
		page, err := agent.ListPage(ctx, parent, opts)
		if err != nil {
			return err
		}
		if err := check(page.Files); err != nil {
			return err
		}
		opts.Offset += len(page.Files)
		if opts.Offset >= page.Total {
			return nil
		}
		if len(page.Files) == 0 {
			return errors.New("incomplete directory listing")
		}
	}
}

// Two concurrent requests on the same connection must not both see a free
// name. A backend's exclusive operation also covers writers outside this app.
var destinations sync.Map

func withFreeTarget(ctx context.Context, a StorageAdapter, target string, change func() error) error {
	key := struct {
		adapter StorageAdapter
		path    string
	}{a, path.Clean(filepath.ToSlash(target))}
	if _, busy := destinations.LoadOrStore(key, struct{}{}); busy {
		return ErrExists
	}
	defer destinations.Delete(key)
	if err := RequireFree(ctx, a, target); err != nil {
		return err
	}
	return change()
}

func CreateFile(ctx context.Context, a StorageAdapter, target string, r io.Reader) error {
	return withFreeTarget(ctx, a, target, func() error {
		switch backend := a.(type) {
		case *LocalAdapter:
			return backend.write(target, r, 0o644, os.O_EXCL)
		case *WebDAVAdapter:
			return webDAVChangeError(backend.write(backend.createClient, target, r))
		default:
			return a.Write(ctx, target, r, 0o644)
		}
	})
}

func CopyToFree(ctx context.Context, a StorageAdapter, src, dst string) error {
	return withFreeTarget(ctx, a, dst, func() error { return a.Copy(ctx, src, dst) })
}

func RenameToFree(ctx context.Context, a StorageAdapter, src, name string) error {
	dst := path.Join(path.Dir(filepath.ToSlash(src)), name)
	return withFreeTarget(ctx, a, dst, func() error { return a.Rename(ctx, src, name) })
}

// Dropping an item back where it was changes nothing.
func MoveToFree(ctx context.Context, a StorageAdapter, src, dst string) error {
	if path.Clean(filepath.ToSlash(src)) == path.Clean(filepath.ToSlash(dst)) {
		return nil
	}
	return withFreeTarget(ctx, a, dst, func() error { return a.Move(ctx, src, dst) })
}
