package adapter

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gonzalop/ftp/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedDirDriver serves a local directory but refuses to list any directory
// called "locked".
type lockedDirDriver struct{ server.Driver }

type lockedDirContext struct{ server.ClientContext }

func (d lockedDirDriver) Authenticate(user, pass, host string, ip net.IP) (server.ClientContext, error) {
	c, err := d.Driver.Authenticate(user, pass, host, ip)
	return lockedDirContext{c}, err
}

func (c lockedDirContext) ListDir(path string) ([]os.FileInfo, error) {
	if filepath.Base(path) == "locked" {
		return nil, os.ErrPermission
	}
	return c.ClientContext.ListDir(path)
}

// newLocalFTP returns an adapter connected to an in-process FTP server, the
// directory it serves and the directory its temporary files go to.
func newLocalFTP(t *testing.T, opts ...server.Option) (a *FTPAdapter, root, spool string) {
	t.Helper()
	root, spool = t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", spool)
	driver, err := server.NewFSDriver(root, server.WithAuthenticator(func(string, string, string, net.IP) (string, bool, error) {
		return root, false, nil
	}))
	require.NoError(t, err)
	srv, err := server.NewServer("127.0.0.1:0", append(opts, server.WithDriver(lockedDirDriver{driver}))...)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })
	addr, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	a, err = NewFTPAdapter(FTPConfig{Host: "127.0.0.1", Port: addr.Port, Username: "u", Password: "p"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a, root, spool
}

func assertNoSpoolFiles(t *testing.T, spool string) {
	t.Helper()
	left, err := os.ReadDir(spool)
	require.NoError(t, err)
	assert.Empty(t, left, "temporary files left behind")
}

func TestFTPCompressWritesACompleteArchive(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	want := map[string]string{"site/": "", "site/index.html": "<h1>hi</h1>", "site/img/": "", "site/img/logo.png": "\x89PNG\x00\xff", "notes.txt": ""}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "site/img"), 0o750))
	for name, content := range want {
		if name[len(name)-1] != '/' {
			require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
		}
	}

	require.NoError(t, a.Compress(t.Context(), []string{"site", "notes.txt"}, "out.zip", "zip"))
	zr, err := zip.OpenReader(filepath.Join(root, "out.zip"))
	require.NoError(t, err)
	defer zr.Close() //nolint:errcheck
	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(rc)
		require.NoError(t, err)
		got[f.Name] = string(data)
	}
	assert.Equal(t, want, got)

	require.NoError(t, a.Compress(t.Context(), []string{"site", "notes.txt"}, "out.tar.gz", "tar.gz"))
	f, err := os.Open(filepath.Join(root, "out.tar.gz"))
	require.NoError(t, err)
	defer f.Close() //nolint:errcheck
	gr, err := gzip.NewReader(f)
	require.NoError(t, err)
	got = map[string]string{}
	for tr := tar.NewReader(gr); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		data, err := io.ReadAll(tr)
		require.NoError(t, err)
		got[h.Name] = string(data)
	}
	assert.Equal(t, want, got)
	assertNoSpoolFiles(t, spool)
}

// One process serves every tenant, so neither a source file nor the archive
// may be held in memory.
func TestFTPCompressStagesFilesOnDisk(t *testing.T) {
	const size = 64 << 20
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "big.bin"), nil, 0o600))
	require.NoError(t, os.Truncate(filepath.Join(root, "big.bin"), size))

	for _, format := range []string{"zip", "tar.gz"} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		require.NoError(t, a.Compress(t.Context(), []string{"big.bin"}, "out."+format, format))
		runtime.ReadMemStats(&after)
		assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(size/4), format)
	}
	assertNoSpoolFiles(t, spool)
}

func TestFTPCompressFailsRatherThanLeaveFilesOut(t *testing.T) {
	a, root, spool := newLocalFTP(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "site/locked"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "site/index.html"), []byte("hi"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "huge.bin"), nil, 0o600))
	require.NoError(t, os.Truncate(filepath.Join(root, "huge.bin"), maxArchiveEntryBytes+1))

	for _, format := range []string{"zip", "tar.gz"} {
		require.Error(t, a.Compress(t.Context(), []string{"site"}, "out."+format, format), "a directory that cannot be read")
		require.ErrorContains(t, a.Compress(t.Context(), []string{"huge.bin"}, "out."+format, format), "limit")
		assert.NoFileExists(t, filepath.Join(root, "out."+format))
	}
	assertNoSpoolFiles(t, spool)
}
