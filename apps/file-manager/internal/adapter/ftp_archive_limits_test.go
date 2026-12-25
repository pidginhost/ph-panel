package adapter

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFTPArchiveCancellationDuringLastEntry(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "source"), []byte("ok"), 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := a.walkForArchive(ctx, []string{"/source"}, func(_ string, _ int64, _ io.Reader) error {
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	assertNoSpoolFiles(t, spool)
}

func TestFTPArchiveDoesNotReplaceItsSource(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "existing.zip"), []byte("keep"), 0o600))
	require.Error(t, a.Compress(t.Context(), []string{"existing.zip"}, "./existing.zip", "zip"))
	content, err := os.ReadFile(filepath.Join(root, "existing.zip"))
	require.NoError(t, err)
	require.Equal(t, "keep", string(content))
	assertNoSpoolFiles(t, spool)
}

func TestFTPArchiveCannotExceedRemainingSpace(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "source"), []byte("file grew"), 0o600))
	budget := archiveBudget{bytes: maxArchiveExpandedBytes - 3}
	err := a.addSpooled(t.Context(), "/source", "source", &budget, func(string, int64, io.Reader) error {
		t.Fatal("file larger than remaining space was added")
		return nil
	})
	require.ErrorContains(t, err, "limit")
	assertNoSpoolFiles(t, spool)
}

func TestFTPArchiveWriterChecksFinalBytes(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "source"), []byte("data"), 0o600))
	for _, compress := range []func(context.Context, []string, io.Writer) error{a.compressZip, a.compressTarGz} {
		dst := &archiveSpoolWriter{ctx: t.Context(), dst: io.Discard, remaining: 16}
		require.ErrorContains(t, compress(t.Context(), []string{"/source"}, dst), "limit")
		assertNoSpoolFiles(t, spool)
	}
}
