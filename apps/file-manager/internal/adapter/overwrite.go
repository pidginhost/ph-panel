package adapter

import (
	"context"
	"errors"
	"path"
	"path/filepath"
)

// ErrExists reports a new name that another file or folder already has.
var ErrExists = errors.New("an item with this name already exists")

// RequireFree returns ErrExists when target is taken. Storage backends replace
// an existing target without a word, and report a missing one in ways that
// cannot be told from other failures, so this looks for the name in its folder.
//
// shortcut: a file that appears between this check and the change is still
// replaced; use a no-overwrite option of the backends once all of them have one.
func RequireFree(ctx context.Context, a StorageAdapter, target string) error {
	target = path.Clean(filepath.ToSlash(target))
	parent := path.Dir(target)
	if parent == target { // the root
		return ErrExists
	}
	entries, err := a.List(ctx, parent, true)
	if err != nil {
		// A folder that does not exist yet holds nothing to replace.
		if parentErr := RequireFree(ctx, a, parent); !errors.Is(parentErr, ErrExists) {
			return parentErr
		}
		return err
	}
	for _, entry := range entries {
		if entry.Name == path.Base(target) {
			return ErrExists
		}
	}
	return nil
}

// MoveToFree moves src to dst unless dst is taken. Dropping an item back where
// it was changes nothing.
func MoveToFree(ctx context.Context, a StorageAdapter, src, dst string) error {
	if path.Clean(filepath.ToSlash(src)) == path.Clean(filepath.ToSlash(dst)) {
		return nil
	}
	if err := RequireFree(ctx, a, dst); err != nil {
		return err
	}
	return a.Move(ctx, src, dst)
}
