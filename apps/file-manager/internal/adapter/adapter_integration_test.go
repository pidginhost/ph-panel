package adapter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// AdapterCapabilities describes what a particular adapter supports.
// Used to skip tests for known limitations (e.g., FTP doesn't support chmod).
type AdapterCapabilities struct {
	SupportsChmod       bool // FTP generally does not
	SupportsHiddenFiles bool // Some FTP servers don't list dotfiles
	ErrorsOnListMissing bool // Some FTP servers return empty list for nonexistent dirs
	SupportsConcurrent  bool // FTP single-connection adapters are not concurrent-safe
}

// DefaultCapabilities returns capabilities for a full-featured adapter.
func DefaultCapabilities() AdapterCapabilities {
	return AdapterCapabilities{
		SupportsChmod:       true,
		SupportsHiddenFiles: true,
		ErrorsOnListMissing: true,
		SupportsConcurrent:  true,
	}
}

// AdapterIntegrationSuite runs the full StorageAdapter contract test suite
// against any implementation. Call this from each adapter's test file.
func AdapterIntegrationSuite(t *testing.T, newAdapter func(t *testing.T) (StorageAdapter, string)) {
	AdapterIntegrationSuiteWithCaps(t, newAdapter, DefaultCapabilities())
}

// AdapterIntegrationSuiteWithCaps runs the suite with explicit capability flags.
func AdapterIntegrationSuiteWithCaps(t *testing.T, newAdapter func(t *testing.T) (StorageAdapter, string), caps AdapterCapabilities) {
	t.Helper()

	t.Run("List", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		// Seed data
		mustWrite(t, a, ctx, "alpha.txt", "aaa")
		mustWrite(t, a, ctx, "beta.txt", "bbb")
		mustWrite(t, a, ctx, ".dotfile", "hidden")
		mustMkdir(t, a, ctx, "gamma")
		mustWrite(t, a, ctx, "gamma/delta.txt", "ddd")

		t.Run("excludes hidden by default", func(t *testing.T) {
			files, err := a.List(ctx, ".", false)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if strings.HasPrefix(f.Name, ".") {
					t.Errorf("hidden file %q should be excluded", f.Name)
				}
			}
			assertFileInList(t, files, "alpha.txt", false)
			assertFileInList(t, files, "beta.txt", false)
			assertFileInList(t, files, "gamma", true)
		})

		t.Run("paginated listing", func(t *testing.T) {
			// Create enough files for pagination
			for i := 0; i < 10; i++ {
				mustWrite(t, a, ctx, fmt.Sprintf("page_%02d.txt", i), fmt.Sprintf("content %d", i))
			}

			// First page
			result, err := a.ListPage(ctx, ".", ListOptions{ShowHidden: false, Offset: 0, Limit: 3})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Files) != 3 {
				t.Errorf("page 1: got %d files, want 3", len(result.Files))
			}
			if result.Total < 10 {
				t.Errorf("total = %d, want >= 10", result.Total)
			}

			// Second page
			result2, err := a.ListPage(ctx, ".", ListOptions{ShowHidden: false, Offset: 3, Limit: 3})
			if err != nil {
				t.Fatal(err)
			}
			if len(result2.Files) != 3 {
				t.Errorf("page 2: got %d files, want 3", len(result2.Files))
			}

			// No overlap between pages
			for _, f1 := range result.Files {
				for _, f2 := range result2.Files {
					if f1.Name == f2.Name {
						t.Errorf("overlap between pages: %s", f1.Name)
					}
				}
			}

			// No limit = all files
			all, err := a.ListPage(ctx, ".", ListOptions{ShowHidden: false, Offset: 0, Limit: 0})
			if err != nil {
				t.Fatal(err)
			}
			if len(all.Files) < 10 {
				t.Errorf("all files: got %d, want >= 10", len(all.Files))
			}

			// Offset past end
			empty, err := a.ListPage(ctx, ".", ListOptions{ShowHidden: false, Offset: 9999, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(empty.Files) != 0 {
				t.Errorf("past-end page: got %d files, want 0", len(empty.Files))
			}
		})

		t.Run("includes hidden when requested", func(t *testing.T) {
			if !caps.SupportsHiddenFiles {
				t.Skip("adapter does not support hidden file listing")
			}
			files, err := a.List(ctx, ".", true)
			if err != nil {
				t.Fatal(err)
			}
			assertFileInList(t, files, ".dotfile", false)
		})

		t.Run("lists subdirectory contents", func(t *testing.T) {
			files, err := a.List(ctx, "gamma", false)
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 {
				t.Fatalf("expected 1 file in gamma, got %d", len(files))
			}
			if files[0].Name != "delta.txt" {
				t.Errorf("expected delta.txt, got %s", files[0].Name)
			}
		})

		t.Run("returns error for nonexistent directory", func(t *testing.T) {
			if !caps.ErrorsOnListMissing {
				t.Skip("adapter returns empty list for nonexistent directories")
			}
			_, err := a.List(ctx, "nonexistent", false)
			if err == nil {
				t.Fatal("expected error")
			}
		})

		t.Run("returns correct metadata", func(t *testing.T) {
			files, err := a.List(ctx, ".", false)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				if f.Name == "alpha.txt" {
					if f.Size != 3 {
						t.Errorf("alpha.txt size = %d, want 3", f.Size)
					}
					if f.IsDir {
						t.Error("alpha.txt should not be a directory")
					}
					if f.MimeType == "" {
						t.Error("mime type should not be empty")
					}
					if f.ModTime.IsZero() {
						t.Error("mod time should not be zero")
					}
				}
				if f.Name == "gamma" {
					if !f.IsDir {
						t.Error("gamma should be a directory")
					}
				}
			}
		})
	})

	t.Run("Stat", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()
		mustWrite(t, a, ctx, "info.txt", "hello world")
		mustMkdir(t, a, ctx, "folder")

		t.Run("file", func(t *testing.T) {
			info, err := a.Stat(ctx, "info.txt")
			if err != nil {
				t.Fatal(err)
			}
			if info.Name != "info.txt" {
				t.Errorf("name = %q, want info.txt", info.Name)
			}
			if info.Size != 11 {
				t.Errorf("size = %d, want 11", info.Size)
			}
			if info.IsDir {
				t.Error("should not be directory")
			}
		})

		t.Run("directory", func(t *testing.T) {
			info, err := a.Stat(ctx, "folder")
			if err != nil {
				t.Fatal(err)
			}
			if !info.IsDir {
				t.Error("should be directory")
			}
		})

		t.Run("nonexistent", func(t *testing.T) {
			_, err := a.Stat(ctx, "nope")
			if err == nil {
				t.Fatal("expected error")
			}
		})
	})

	t.Run("ReadWrite", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("write then read", func(t *testing.T) {
			content := "the quick brown fox"
			err := a.Write(ctx, "fox.txt", strings.NewReader(content), 0o644)
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "fox.txt")
			if got != content {
				t.Errorf("got %q, want %q", got, content)
			}
		})

		t.Run("overwrite existing file", func(t *testing.T) {
			mustWrite(t, a, ctx, "over.txt", "first")
			mustWrite(t, a, ctx, "over.txt", "second")
			got := mustRead(t, a, ctx, "over.txt")
			if got != "second" {
				t.Errorf("got %q, want 'second'", got)
			}
		})

		t.Run("write creates intermediate directories", func(t *testing.T) {
			err := a.Write(ctx, "a/b/c/deep.txt", strings.NewReader("deep"), 0o644)
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "a/b/c/deep.txt")
			if got != "deep" {
				t.Errorf("got %q, want 'deep'", got)
			}
		})

		t.Run("write empty file", func(t *testing.T) {
			err := a.Write(ctx, "empty.txt", strings.NewReader(""), 0o644)
			if err != nil {
				t.Fatal(err)
			}
			info, err := a.Stat(ctx, "empty.txt")
			if err != nil {
				t.Fatal(err)
			}
			if info.Size != 0 {
				t.Errorf("size = %d, want 0", info.Size)
			}
		})

		t.Run("write binary content", func(t *testing.T) {
			data := []byte{0x00, 0x01, 0xFF, 0xFE, 0x89, 0x50, 0x4E, 0x47}
			err := a.Write(ctx, "binary.bin", bytes.NewReader(data), 0o644)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := a.Read(ctx, "binary.bin")
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close() //nolint:errcheck
			got, _ := io.ReadAll(rc)
			if !bytes.Equal(got, data) {
				t.Errorf("binary content mismatch")
			}
		})

		t.Run("read nonexistent", func(t *testing.T) {
			_, err := a.Read(ctx, "nope.txt")
			if err == nil {
				t.Fatal("expected error")
			}
		})
	})

	t.Run("Mkdir", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("create single directory", func(t *testing.T) {
			err := a.Mkdir(ctx, "mydir", 0o755)
			if err != nil {
				t.Fatal(err)
			}
			info, err := a.Stat(ctx, "mydir")
			if err != nil {
				t.Fatal(err)
			}
			if !info.IsDir {
				t.Error("should be directory")
			}
		})

		t.Run("create nested directories", func(t *testing.T) {
			err := a.Mkdir(ctx, "x/y/z", 0o755)
			if err != nil {
				t.Fatal(err)
			}
			info, err := a.Stat(ctx, "x/y/z")
			if err != nil {
				t.Fatal(err)
			}
			if !info.IsDir {
				t.Error("should be directory")
			}
		})

		t.Run("idempotent on existing directory", func(t *testing.T) {
			mustMkdir(t, a, ctx, "existing")
			err := a.Mkdir(ctx, "existing", 0o755)
			if err != nil {
				t.Fatalf("should not error on existing dir: %v", err)
			}
		})
	})

	t.Run("Delete", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("delete file", func(t *testing.T) {
			mustWrite(t, a, ctx, "deleteme.txt", "bye")
			err := a.Delete(ctx, "deleteme.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Stat(ctx, "deleteme.txt")
			if err == nil {
				t.Error("file should be gone")
			}
		})

		t.Run("delete directory with contents", func(t *testing.T) {
			mustMkdir(t, a, ctx, "dir/sub")
			mustWrite(t, a, ctx, "dir/sub/file.txt", "data")
			mustWrite(t, a, ctx, "dir/other.txt", "data")
			err := a.Delete(ctx, "dir")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Stat(ctx, "dir")
			if err == nil {
				t.Error("directory should be gone")
			}
		})

		t.Run("delete nonexistent is idempotent", func(t *testing.T) {
			// Some adapters (local) treat this as a no-op (os.RemoveAll behavior).
			// Others may return an error. Both are acceptable.
			_ = a.Delete(ctx, "ghost.txt")
		})

		t.Run("cannot delete root", func(t *testing.T) {
			err := a.Delete(ctx, ".")
			if err == nil {
				t.Fatal("should not delete root")
			}
		})
	})

	t.Run("Move", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("move file", func(t *testing.T) {
			mustWrite(t, a, ctx, "src.txt", "moveme")
			err := a.Move(ctx, "src.txt", "dst.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Stat(ctx, "src.txt")
			if err == nil {
				t.Error("source should be gone")
			}
			got := mustRead(t, a, ctx, "dst.txt")
			if got != "moveme" {
				t.Errorf("content = %q, want 'moveme'", got)
			}
		})

		t.Run("move file into directory", func(t *testing.T) {
			mustWrite(t, a, ctx, "tomove.txt", "data")
			mustMkdir(t, a, ctx, "target")
			err := a.Move(ctx, "tomove.txt", "target/tomove.txt")
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "target/tomove.txt")
			if got != "data" {
				t.Errorf("content = %q", got)
			}
		})

		t.Run("move directory", func(t *testing.T) {
			mustMkdir(t, a, ctx, "srcdir")
			mustWrite(t, a, ctx, "srcdir/child.txt", "child")
			err := a.Move(ctx, "srcdir", "dstdir")
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "dstdir/child.txt")
			if got != "child" {
				t.Errorf("content = %q", got)
			}
		})
	})

	t.Run("Copy", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("copy file", func(t *testing.T) {
			mustWrite(t, a, ctx, "original.txt", "original")
			err := a.Copy(ctx, "original.txt", "clone.txt")
			if err != nil {
				t.Fatal(err)
			}
			// Both exist
			got1 := mustRead(t, a, ctx, "original.txt")
			got2 := mustRead(t, a, ctx, "clone.txt")
			if got1 != "original" || got2 != "original" {
				t.Errorf("original=%q clone=%q", got1, got2)
			}
		})

		t.Run("copy directory recursively", func(t *testing.T) {
			mustMkdir(t, a, ctx, "cpdir/sub")
			mustWrite(t, a, ctx, "cpdir/a.txt", "aaa")
			mustWrite(t, a, ctx, "cpdir/sub/b.txt", "bbb")
			err := a.Copy(ctx, "cpdir", "cpdir_copy")
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "cpdir_copy/sub/b.txt")
			if got != "bbb" {
				t.Errorf("nested copy content = %q", got)
			}
			// Original still intact
			got2 := mustRead(t, a, ctx, "cpdir/sub/b.txt")
			if got2 != "bbb" {
				t.Error("original should still exist")
			}
		})

		t.Run("copy preserves content integrity", func(t *testing.T) {
			// Write a larger file with known content
			big := strings.Repeat("ABCDEFGHIJ", 1000) // 10KB
			mustWrite(t, a, ctx, "big.txt", big)
			err := a.Copy(ctx, "big.txt", "big_copy.txt")
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "big_copy.txt")
			if got != big {
				t.Errorf("content mismatch: len(got)=%d, want %d", len(got), len(big))
			}
		})
	})

	t.Run("Rename", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		t.Run("rename file", func(t *testing.T) {
			mustWrite(t, a, ctx, "old.txt", "data")
			err := a.Rename(ctx, "old.txt", "new.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Stat(ctx, "old.txt")
			if err == nil {
				t.Error("old name should not exist")
			}
			got := mustRead(t, a, ctx, "new.txt")
			if got != "data" {
				t.Errorf("content = %q", got)
			}
		})

		t.Run("rename directory", func(t *testing.T) {
			mustMkdir(t, a, ctx, "olddir")
			mustWrite(t, a, ctx, "olddir/file.txt", "inside")
			err := a.Rename(ctx, "olddir", "newdir")
			if err != nil {
				t.Fatal(err)
			}
			got := mustRead(t, a, ctx, "newdir/file.txt")
			if got != "inside" {
				t.Errorf("content = %q", got)
			}
		})

		t.Run("rejects path separator in new name", func(t *testing.T) {
			mustWrite(t, a, ctx, "safe.txt", "data")
			err := a.Rename(ctx, "safe.txt", "sub/evil.txt")
			if err == nil {
				t.Fatal("should reject path separator")
			}
		})

		t.Run("rejects non-file names", func(t *testing.T) {
			for _, name := range []string{"", ".", ".."} {
				if err := a.Rename(ctx, "safe.txt", name); err == nil {
					t.Fatalf("Rename accepted invalid name %q", name)
				}
			}
		})
	})

	t.Run("Chmod", func(t *testing.T) {
		if !caps.SupportsChmod {
			t.Skip("adapter does not support chmod")
		}
		a, _ := newAdapter(t)
		ctx := context.Background()

		mustWrite(t, a, ctx, "perms.txt", "data")
		err := a.Chmod(ctx, "perms.txt", 0o755)
		if err != nil {
			t.Fatal(err)
		}
		info, err := a.Stat(ctx, "perms.txt")
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode.Perm() != 0o755 {
			t.Errorf("mode = %o, want 0755", info.Mode.Perm())
		}

		// Change back
		err = a.Chmod(ctx, "perms.txt", 0o600)
		if err != nil {
			t.Fatal(err)
		}
		info, _ = a.Stat(ctx, "perms.txt")
		if info.Mode.Perm() != 0o600 {
			t.Errorf("mode = %o, want 0600", info.Mode.Perm())
		}
	})

	t.Run("Compress_Extract", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		// Seed
		mustMkdir(t, a, ctx, "project/src")
		mustWrite(t, a, ctx, "project/readme.md", "# Hello")
		mustWrite(t, a, ctx, "project/src/main.go", "package main")

		for _, format := range []string{"zip", "tar.gz"} {
			t.Run(format, func(t *testing.T) {
				archiveName := "archive." + format
				err := a.Compress(ctx, []string{"project"}, archiveName, format)
				if err != nil {
					t.Fatal(err)
				}

				// Archive file should exist
				info, err := a.Stat(ctx, archiveName)
				if err != nil {
					t.Fatal(err)
				}
				if info.Size == 0 {
					t.Error("archive should not be empty")
				}

				// Extract
				extractDir := "extracted_" + strings.ReplaceAll(format, ".", "_")
				mustMkdir(t, a, ctx, extractDir)
				err = a.Extract(ctx, archiveName, extractDir)
				if err != nil {
					t.Fatal(err)
				}

				// Verify contents
				got := mustRead(t, a, ctx, extractDir+"/project/readme.md")
				if got != "# Hello" {
					t.Errorf("readme content = %q", got)
				}
				got2 := mustRead(t, a, ctx, extractDir+"/project/src/main.go")
				if got2 != "package main" {
					t.Errorf("main.go content = %q", got2)
				}
			})
		}

		t.Run("unsupported format", func(t *testing.T) {
			err := a.Compress(ctx, []string{"project"}, "archive.rar", "rar")
			if err == nil {
				t.Fatal("should reject unsupported format")
			}
		})
	})

	t.Run("Search", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		mustMkdir(t, a, ctx, "docs")
		mustWrite(t, a, ctx, "docs/readme.md", "readme")
		mustWrite(t, a, ctx, "docs/guide.md", "guide")
		mustWrite(t, a, ctx, "docs/notes.txt", "notes")
		mustMkdir(t, a, ctx, "docs/archive")
		mustWrite(t, a, ctx, "docs/archive/old-readme.md", "old")

		t.Run("finds files by partial name", func(t *testing.T) {
			results, err := a.Search(ctx, "docs", "readme")
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 2 {
				t.Errorf("expected 2 results (readme.md + old-readme.md), got %d", len(results))
			}
		})

		t.Run("case insensitive", func(t *testing.T) {
			results, err := a.Search(ctx, "docs", "README")
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 2 {
				t.Errorf("expected 2 results, got %d", len(results))
			}
		})

		t.Run("finds by extension", func(t *testing.T) {
			results, err := a.Search(ctx, "docs", ".md")
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 3 {
				t.Errorf("expected 3 .md files, got %d", len(results))
			}
		})

		t.Run("no results", func(t *testing.T) {
			results, err := a.Search(ctx, "docs", "nonexistent")
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 0 {
				t.Errorf("expected 0 results, got %d", len(results))
			}
		})
	})

	t.Run("PathTraversal", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		traversalPaths := []string{
			"../../etc/passwd",
			"../../../tmp",
			"subdir/../../etc",
		}

		for _, p := range traversalPaths {
			t.Run("List_"+p, func(t *testing.T) {
				_, err := a.List(ctx, p, false)
				if err == nil {
					t.Errorf("List(%q) should be rejected", p)
				}
			})
			t.Run("Read_"+p, func(t *testing.T) {
				_, err := a.Read(ctx, p)
				if err == nil {
					t.Errorf("Read(%q) should be rejected", p)
				}
			})
			t.Run("Write_"+p, func(t *testing.T) {
				err := a.Write(ctx, p, strings.NewReader("evil"), 0o644)
				if err == nil {
					t.Errorf("Write(%q) should be rejected", p)
				}
			})
			t.Run("Delete_"+p, func(t *testing.T) {
				err := a.Delete(ctx, p)
				if err == nil {
					t.Errorf("Delete(%q) should be rejected", p)
				}
			})
		}
	})

	t.Run("SpecialCharacters", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		names := []string{
			"file with spaces.txt",
			"file-with-dashes.txt",
			"file_with_underscores.txt",
			"file.multiple.dots.txt",
			"UPPERCASE.TXT",
			"MiXeD.CaSe.Txt",
		}

		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				content := "content of " + name
				err := a.Write(ctx, name, strings.NewReader(content), 0o644)
				if err != nil {
					t.Fatalf("Write(%q): %v", name, err)
				}
				got := mustRead(t, a, ctx, name)
				if got != content {
					t.Errorf("content = %q, want %q", got, content)
				}
			})
		}
	})

	t.Run("ConcurrentOperations", func(t *testing.T) {
		if !caps.SupportsConcurrent {
			t.Skip("adapter does not support concurrent operations")
		}
		a, _ := newAdapter(t)
		ctx := context.Background()

		// Concurrent writes to different files
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				name := filepath.Join("concurrent", strings.ReplaceAll(
					strings.ReplaceAll(filepath.Base(t.Name()), "/", "_"),
					" ", "_",
				)+string(rune('a'+i))+".txt")
				content := strings.Repeat("x", 100*(i+1))
				if err := a.Write(ctx, name, strings.NewReader(content), 0o644); err != nil {
					t.Errorf("concurrent write %d: %v", i, err)
				}
			}(i)
		}
		wg.Wait()

		// Verify all files exist
		files, err := a.List(ctx, "concurrent", false)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 20 {
			t.Errorf("expected 20 files, got %d", len(files))
		}
	})

	t.Run("FullWorkflow", func(t *testing.T) {
		a, _ := newAdapter(t)
		ctx := context.Background()

		// 1. Create directory structure
		mustMkdir(t, a, ctx, "project/src")
		mustMkdir(t, a, ctx, "project/docs")

		// 2. Write files
		mustWrite(t, a, ctx, "project/src/main.go", "package main\n\nfunc main() {}")
		mustWrite(t, a, ctx, "project/docs/readme.md", "# My Project")
		if caps.SupportsHiddenFiles {
			mustWrite(t, a, ctx, "project/.gitignore", "*.exe\n*.bin")
		}

		// 3. List and verify
		files, err := a.List(ctx, "project", false)
		if err != nil {
			t.Fatal(err)
		}
		if caps.SupportsHiddenFiles {
			if len(files) != 2 { // src, docs (.gitignore hidden)
				t.Errorf("expected 2 visible items, got %d", len(files))
			}
		}

		if caps.SupportsHiddenFiles {
			files, err = a.List(ctx, "project", true)
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 3 { // src, docs, .gitignore
				t.Errorf("expected 3 items with hidden, got %d", len(files))
			}
		}

		// 4. Copy a file
		err = a.Copy(ctx, "project/src/main.go", "project/src/main_backup.go")
		if err != nil {
			t.Fatal(err)
		}

		// 5. Rename
		err = a.Rename(ctx, "project/docs/readme.md", "README.md")
		if err != nil {
			t.Fatal(err)
		}
		got := mustRead(t, a, ctx, "project/docs/README.md")
		if got != "# My Project" {
			t.Errorf("renamed file content = %q", got)
		}

		// 6. Move
		err = a.Move(ctx, "project/src/main_backup.go", "project/docs/main_backup.go")
		if err != nil {
			t.Fatal(err)
		}

		// 7. Search
		results, err := a.Search(ctx, "project", "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 2 { // main.go + main_backup.go
			t.Errorf("expected 2 search results, got %d", len(results))
		}

		// 8. Compress, delete, extract, chmod — these are tested individually
		// in their own test groups. Here we do the round-trip only for adapters
		// that support reliable recursive delete (FTP servers have stale handle issues).
		err = a.Compress(ctx, []string{"project"}, "project.zip", "zip")
		if err != nil {
			t.Fatal(err)
		}

		if caps.SupportsConcurrent {
			// Only do the delete+extract cycle on reliable adapters
			err = a.Delete(ctx, "project")
			if err != nil {
				t.Fatal(err)
			}

			err = a.Extract(ctx, "project.zip", "restored")
			if err != nil {
				t.Fatal(err)
			}

			got = mustRead(t, a, ctx, "restored/project/src/main.go")
			if got != "package main\n\nfunc main() {}" {
				t.Errorf("restored content = %q", got)
			}

			if caps.SupportsChmod {
				err = a.Chmod(ctx, "restored/project/src/main.go", 0o755)
				if err != nil {
					t.Fatal(err)
				}
				info, _ := a.Stat(ctx, "restored/project/src/main.go")
				if info.Mode.Perm() != 0o755 {
					t.Errorf("permissions = %o, want 0755", info.Mode.Perm())
				}
			}
		}
	})
}

// --- Test helpers ---

func mustWrite(t *testing.T, a StorageAdapter, ctx context.Context, path, content string) {
	t.Helper()
	if err := a.Write(ctx, path, strings.NewReader(content), 0o644); err != nil {
		t.Fatalf("mustWrite(%q): %v", path, err)
	}
}

func mustMkdir(t *testing.T, a StorageAdapter, ctx context.Context, path string) {
	t.Helper()
	if err := a.Mkdir(ctx, path, 0o755); err != nil {
		t.Fatalf("mustMkdir(%q): %v", path, err)
	}
}

func mustRead(t *testing.T, a StorageAdapter, ctx context.Context, path string) string {
	t.Helper()
	rc, err := a.Read(ctx, path)
	if err != nil {
		t.Fatalf("mustRead(%q): %v", path, err)
	}
	defer rc.Close() //nolint:errcheck
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("mustRead(%q) ReadAll: %v", path, err)
	}
	return string(data)
}

func assertFileInList(t *testing.T, files []FileInfo, name string, expectDir bool) {
	t.Helper()
	for _, f := range files {
		if f.Name == name {
			if f.IsDir != expectDir {
				t.Errorf("%q: IsDir = %v, want %v", name, f.IsDir, expectDir)
			}
			return
		}
	}
	t.Errorf("file %q not found in listing", name)
}
