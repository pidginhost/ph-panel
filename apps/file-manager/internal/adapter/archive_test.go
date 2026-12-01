package adapter

import (
	"bytes"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A prefix test without a separator lets an entry land in a sibling directory
// whose name merely starts with the destination name.
func TestSafeJoinSlashRejectsSiblingPrefixEscape(t *testing.T) {
	_, err := safeJoinSlash("/home/user/out", "../outsider/evil")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "outsider")
}

func TestSafeJoinSlashRejectsParentEntries(t *testing.T) {
	for _, name := range []string{"../evil", "../../etc/passwd", "a/../../evil"} {
		t.Run(name, func(t *testing.T) {
			_, err := safeJoinSlash("/home/user/out", name)
			assert.Error(t, err)
		})
	}
}

// An absolute entry name is confined under the destination rather than
// rejected, which is what a rooted extraction should do with "/etc/passwd".
func TestSafeJoinSlashConfinesAbsoluteEntries(t *testing.T) {
	got, err := safeJoinSlash("/home/user/out", "/etc/passwd")

	require.NoError(t, err)
	assert.Equal(t, "/home/user/out/etc/passwd", got)
}

func TestSafeJoinSlashAcceptsEntriesInsideDest(t *testing.T) {
	got, err := safeJoinSlash("/home/user/out", "a/b/c.txt")

	require.NoError(t, err)
	assert.Equal(t, "/home/user/out/a/b/c.txt", got)
}

func TestSafeJoinSlashAcceptsEntriesAtRemoteRoot(t *testing.T) {
	got, err := safeJoinSlash("/", "a/b.txt")

	require.NoError(t, err)
	assert.Equal(t, "/a/b.txt", got)
}

func TestSafeJoinFSRejectsEscapes(t *testing.T) {
	dest := filepath.Join("home", "user", "out")

	_, err := safeJoinFS(dest, filepath.Join("..", "outsider", "evil"))

	assert.Error(t, err)
}

func TestSafeJoinFSAcceptsEntriesInsideDest(t *testing.T) {
	dest := filepath.Join("home", "user", "out")

	got, err := safeJoinFS(dest, filepath.Join("a", "b.txt"))

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dest, "a", "b.txt"), got)
}

func TestSafeJoinFSAcceptsEntriesAtFilesystemRoot(t *testing.T) {
	root := string(filepath.Separator)
	got, err := safeJoinFS(root, filepath.Join("a", "b.txt"))

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "a", "b.txt"), got)
}

// An archive is untrusted input, so a setuid or setgid bit declared in a
// header must never reach the extracted file.
func TestArchiveFileModeStripsSetuidAndSetgid(t *testing.T) {
	got := archiveFileMode(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky|0o755, 0o644)

	assert.Equal(t, fs.FileMode(0o755), got)
	assert.Zero(t, got&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
}

func TestArchiveFileModeFallsBackWhenHeaderHasNoPermissions(t *testing.T) {
	assert.Equal(t, fs.FileMode(0o644), archiveFileMode(0, 0o644))
}

// A malformed entry that understates its size must not keep streaming into
// the destination after the declared bytes have been copied.
func TestCopyBoundedRejectsEntryLongerThanDeclared(t *testing.T) {
	var out bytes.Buffer

	err := copyBounded(&out, strings.NewReader("far more than declared"), 4)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "declared size")
}

func TestCopyBoundedAcceptsEntryAtDeclaredSize(t *testing.T) {
	var out bytes.Buffer

	require.NoError(t, copyBounded(&out, strings.NewReader("abcd"), 4))
	assert.Equal(t, "abcd", out.String())
}

func TestCopyBoundedRejectsEntryShorterThanDeclared(t *testing.T) {
	var out bytes.Buffer

	err := copyBounded(&out, strings.NewReader("abc"), 4)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "shorter")
}

func TestArchiveBudgetRejectsOversizedEntry(t *testing.T) {
	var budget archiveBudget

	err := budget.reserve(maxArchiveEntryBytes + 1)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "entry exceeds")
}

func TestArchiveBudgetRejectsOversizedExpansion(t *testing.T) {
	budget := archiveBudget{bytes: maxArchiveExpandedBytes - 1}

	err := budget.reserve(2)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "expands beyond")
}

func TestArchiveBudgetRejectsTooManyEntries(t *testing.T) {
	budget := archiveBudget{entries: maxArchiveEntries}

	err := budget.reserve(0)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "entries")
}

func TestReadCappedRejectsOversizedArchive(t *testing.T) {
	_, err := readCapped(strings.NewReader("12345"), 4)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "compressed-size")
}

func TestCappedBufferRejectsOversizedArchive(t *testing.T) {
	buffer := cappedBuffer{limit: 4}

	_, err := buffer.Write([]byte("12345"))

	require.Error(t, err)
	assert.Empty(t, buffer.Bytes())
}

func TestExactSizeReaderRejectsEntryShorterThanDeclared(t *testing.T) {
	r, err := newExactSizeReader(strings.NewReader("abc"), 4)
	require.NoError(t, err)

	_, err = io.ReadAll(r)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "shorter")
}
