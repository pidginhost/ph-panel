package adapter

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalAdapter_Integration(t *testing.T) {
	AdapterIntegrationSuite(t, func(t *testing.T) (StorageAdapter, string) {
		t.Helper()
		dir := t.TempDir()
		a, err := NewLocalAdapter(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { require.NoError(t, a.Close()) })
		return a, dir
	})
}

func TestLocalAdapter_Construction(t *testing.T) {
	t.Run("valid directory", func(t *testing.T) {
		dir := t.TempDir()
		a, err := NewLocalAdapter(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { require.NoError(t, a.Close()) })
		if a.rootPath != dir {
			t.Errorf("expected root %q, got %q", dir, a.rootPath)
		}
	})

	t.Run("nonexistent directory", func(t *testing.T) {
		_, err := NewLocalAdapter("/nonexistent/path")
		if err == nil {
			t.Fatal("expected error for nonexistent path")
		}
	})

	t.Run("file not directory", func(t *testing.T) {
		dir := t.TempDir()
		f := dir + "/file"
		os.WriteFile(f, []byte("x"), 0o644) //nolint:errcheck
		_, err := NewLocalAdapter(f)
		if err == nil {
			t.Fatal("expected error for non-directory")
		}
	})
}

// A root of "/" confines nothing: every path on the host is inside it, so
// the adapter would hand out the whole filesystem.
func TestNewLocalAdapterRefusesFilesystemRoot(t *testing.T) {
	root := string(filepath.Separator)
	link := filepath.Join(t.TempDir(), "host-root")
	require.NoError(t, os.Symlink(root, link))
	for _, p := range []string{root, root + "..", root + "tmp" + string(filepath.Separator) + "..", link} {
		t.Run(p, func(t *testing.T) {
			a, err := NewLocalAdapter(p)
			require.Error(t, err)
			assert.Nil(t, a)
			assert.Contains(t, err.Error(), "filesystem root")
		})
	}
}

func TestNewLocalAdapterRefusesEmptyRoot(t *testing.T) {
	a, err := NewLocalAdapter("")
	require.Error(t, err)
	assert.Nil(t, a)
}

func TestLocalAdapterKeepsOpenedRoot(t *testing.T) {
	AdapterIntegrationSuite(t, func(t *testing.T) (StorageAdapter, string) {
		t.Helper()
		base := t.TempDir()
		root := filepath.Join(base, "root")
		outside := filepath.Join(base, "outside")
		require.NoError(t, os.Mkdir(root, 0o700))
		require.NoError(t, os.Mkdir(outside, 0o700))
		a, err := NewLocalAdapter(root)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, a.Close()) })
		require.NoError(t, os.Rename(root, filepath.Join(base, "moved")))
		require.NoError(t, os.Symlink(outside, root))
		t.Cleanup(func() {
			entries, err := os.ReadDir(outside)
			require.NoError(t, err)
			assert.Empty(t, entries, "operations must stay in the originally opened directory")
		})
		return a, root
	})
}

func TestLocalAdapterRefusesRootRetargetedToFilesystemRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	require.NoError(t, os.Mkdir(root, 0o700))
	secret := filepath.Join(base, "secret")
	require.NoError(t, os.WriteFile(secret, []byte("outside"), 0o600))
	a, err := NewLocalAdapter(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	require.NoError(t, os.Rename(root, filepath.Join(base, "moved")))
	require.NoError(t, os.Symlink(string(filepath.Separator), root))

	r, err := a.Read(t.Context(), strings.TrimPrefix(secret, string(filepath.Separator)))
	if r != nil {
		require.NoError(t, r.Close())
	}
	require.Error(t, err, "a replaced root must not disclose a file outside the selected directory")
}

func TestLocalAdapterKeepsSymlinkTarget(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	link := filepath.Join(base, "link")
	require.NoError(t, os.Mkdir(target, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(target, "file"), []byte("selected"), 0o600))
	require.NoError(t, os.Symlink(target, link))
	a, err := NewLocalAdapter(link)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	require.NoError(t, os.Rename(link, filepath.Join(base, "old-link")))
	require.NoError(t, os.Symlink(string(filepath.Separator), link))

	for _, path := range []string{"file", filepath.Join(link, "file")} {
		r, err := a.Read(t.Context(), path)
		require.NoError(t, err)
		content, err := io.ReadAll(r)
		require.NoError(t, r.Close())
		require.NoError(t, err)
		assert.Equal(t, "selected", string(content))
	}
}

func TestLocalAdapterCloseDisablesOperations(t *testing.T) {
	a, err := NewLocalAdapter(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, a.Close())
	_, err = a.Stat(t.Context(), ".")
	require.ErrorIs(t, err, os.ErrClosed)
}

func TestDetectMIME(t *testing.T) {
	tests := []struct {
		name     string
		isDir    bool
		expected string
	}{
		{"dir", true, "inode/directory"},
		{"file.go", false, "text/x-go"},
		{"file.ts", false, "text/typescript"},
		{"file.json", false, "application/json"},
		{"file.png", false, "image/png"},
		{"file.jpg", false, "image/jpeg"},
		{"file.pdf", false, "application/pdf"},
		{"file.zip", false, "application/zip"},
		{"file.tar", false, "application/x-tar"},
		{"file.md", false, "text/markdown"},
		{"file.css", false, "text/css"},
		{"file.html", false, "text/html"},
		{"file.svg", false, "image/svg+xml"},
		{"file.txt", false, "text/plain"},
		{"file.unknown", false, "application/octet-stream"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detectMIME(tt.name, tt.isDir)
			if result != tt.expected {
				t.Errorf("detectMIME(%q, %v) = %q, want %q", tt.name, tt.isDir, result, tt.expected)
			}
		})
	}
}

// A prefix test without a separator lets a relative path climb out of the
// root and into a sibling directory whose name merely starts with it.
func TestLocalAdapterResolveRejectsSiblingPrefixEscape(t *testing.T) {
	root, sibling := localRootWithSibling(t)
	a, err := NewLocalAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	for _, p := range []string{"../user2/secret", "../user2", "a/../../user2/secret"} {
		t.Run(p, func(t *testing.T) {
			if _, err := a.resolve(p); err == nil {
				t.Fatalf("resolve(%q) must reject a path outside the root", p)
			}
		})
	}

	if _, err := a.resolve(filepath.Join(sibling, "secret")); err == nil {
		t.Fatal("resolve must reject an absolute path in a sibling directory")
	}
}

func TestLocalAdapterResolveAcceptsPathsInsideRoot(t *testing.T) {
	root, _ := localRootWithSibling(t)
	a, err := NewLocalAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	for _, tc := range []struct{ in, want string }{
		{in: "", want: root},
		{in: ".", want: root},
		{in: "docs/a.txt", want: filepath.Join(root, "docs", "a.txt")},
		{in: filepath.Join(root, "docs"), want: filepath.Join(root, "docs")},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := a.resolve(tc.in)
			if err != nil {
				t.Fatalf("resolve(%q) returned %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("resolve(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// localRootWithSibling builds "<tmp>/user" next to "<tmp>/user2" so the
// sibling name starts with the root name.
func localRootWithSibling(t *testing.T) (root, sibling string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "user")
	sibling = filepath.Join(base, "user2")
	for _, dir := range []string{root, sibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root, sibling
}

func TestLocalAdapterExtractRejectsDestinationSymlinkOutsideRoot(t *testing.T) {
	root, outside := localRootWithSibling(t)
	if err := os.Symlink(outside, filepath.Join(root, "dest")); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	w, err := zw.Create("evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("escaped")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "archive.zip"), archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewLocalAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	err = a.Extract(context.Background(), "archive.zip", "dest")

	if err == nil {
		t.Fatal("Extract must reject a destination symlink outside the adapter root")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("archive escaped through destination symlink: %v", err)
	}
}

func TestLocalAdapterResolveRejectsSymlinkOutsideRoot(t *testing.T) {
	root, outside := localRootWithSibling(t)
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	a, err := NewLocalAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	if _, err := a.Read(context.Background(), "link/secret"); err == nil {
		t.Fatal("Read must reject a symlink that escapes the adapter root")
	}
}

func TestLocalAdapterRenameRejectsParentName(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewLocalAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	err = a.Rename(context.Background(), "file.txt", "..")

	if err == nil {
		t.Fatal("Rename must reject a parent-directory name")
	}
	if _, err := os.Stat(filepath.Join(root, "file.txt")); err != nil {
		t.Fatalf("rejected rename changed the source: %v", err)
	}
}

func TestLocalAdapterCopyRejectsNestedSymlinkOutsideRoot(t *testing.T) {
	root, outside := localRootWithSibling(t)
	require.NoError(t, os.Mkdir(filepath.Join(root, "source"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600))
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "source", "link")); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	a, err := NewLocalAdapter(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	err = a.Copy(context.Background(), "source", "copy")

	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(root, "copy", "link"))
	assert.True(t, os.IsNotExist(statErr), "copy must not read a nested symlink outside the adapter root")
}

func TestLocalAdapterCompressRejectsNestedSymlinkOutsideRoot(t *testing.T) {
	root, outside := localRootWithSibling(t)
	require.NoError(t, os.Mkdir(filepath.Join(root, "source"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600))
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "source", "link")); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	a, err := NewLocalAdapter(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })

	err = a.Compress(context.Background(), []string{"source"}, "archive.zip", "zip")

	require.Error(t, err)
	archive, openErr := zip.OpenReader(filepath.Join(root, "archive.zip"))
	if openErr == nil {
		defer archive.Close() //nolint:errcheck
		for _, entry := range archive.File {
			if entry.Name != filepath.Join("source", "link") {
				continue
			}
			r, readErr := entry.Open()
			require.NoError(t, readErr)
			content, readErr := io.ReadAll(r)
			_ = r.Close()
			require.NoError(t, readErr)
			assert.NotEqual(t, "secret", string(content), "archive must not disclose a file outside the adapter root")
		}
	}
}
