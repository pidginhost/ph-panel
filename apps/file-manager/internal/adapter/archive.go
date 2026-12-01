package adapter

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"path/filepath"
	"strings"
)

// Archive entries are attacker-controlled: the name decides where the entry
// lands, the mode decides what it can do once written, and declared sizes can
// be chosen to exhaust storage or memory. These helpers apply the same path,
// mode, entry-count, and size checks in every extracting adapter.

const (
	maxArchiveEntries         = 100_000
	maxArchiveCompressedBytes = int64(256 << 20)
	maxArchiveEntryBytes      = int64(1 << 30)
	maxArchiveExpandedBytes   = int64(4 << 30)
)

type cappedBuffer struct {
	bytes.Buffer
	limit int64
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if int64(b.Len())+int64(len(p)) > b.limit {
		return 0, fmt.Errorf("archive exceeds the %d-byte compressed-size limit", b.limit)
	}
	return b.Buffer.Write(p)
}

func readCapped(src io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("archive exceeds the %d-byte compressed-size limit", limit)
	}
	return data, nil
}

type archiveBudget struct {
	entries int
	bytes   int64
}

type exactSizeReader struct {
	src       io.Reader
	remaining int64
	checked   bool
}

func newExactSizeReader(src io.Reader, declared int64) (*exactSizeReader, error) {
	if declared < 0 {
		return nil, fmt.Errorf("archive entry declares a negative size")
	}
	return &exactSizeReader{src: src, remaining: declared}, nil
}

func (r *exactSizeReader) Read(p []byte) (int, error) {
	if r.remaining > 0 {
		if int64(len(p)) > r.remaining {
			p = p[:r.remaining]
		}
		n, err := r.src.Read(p)
		r.remaining -= int64(n)
		if err == io.EOF && r.remaining > 0 {
			return n, fmt.Errorf("archive entry is shorter than its declared size")
		}
		return n, err
	}
	if r.checked {
		return 0, io.EOF
	}
	r.checked = true
	var extra [1]byte
	n, err := r.src.Read(extra[:])
	if n > 0 {
		return 0, fmt.Errorf("archive entry is larger than its declared size")
	}
	if err != nil && err != io.EOF {
		return 0, err
	}
	return 0, io.EOF
}

func (b *archiveBudget) reserve(size int64) error {
	if size < 0 {
		return fmt.Errorf("archive entry declares a negative size")
	}
	if b.entries >= maxArchiveEntries {
		return fmt.Errorf("archive contains more than %d entries", maxArchiveEntries)
	}
	if size > maxArchiveEntryBytes {
		return fmt.Errorf("archive entry exceeds the %d-byte extraction limit", maxArchiveEntryBytes)
	}
	if size > maxArchiveExpandedBytes-b.bytes {
		return fmt.Errorf("archive expands beyond the %d-byte extraction limit", maxArchiveExpandedBytes)
	}
	b.entries++
	b.bytes += size
	return nil
}

// safeJoinSlash joins a slash-separated archive entry name onto dest and
// rejects anything that would land outside it. The separator in the prefix
// check is what stops an entry escaping into a sibling directory whose name
// merely starts with dest.
func safeJoinSlash(dest, name string) (string, error) {
	cleanDest := path.Clean(dest)
	target := path.Clean(path.Join(cleanDest, name))
	inside := target == cleanDest
	if cleanDest == "." {
		inside = inside || (!path.IsAbs(target) && target != ".." && !strings.HasPrefix(target, "../"))
	} else {
		prefix := strings.TrimSuffix(cleanDest, "/") + "/"
		inside = inside || strings.HasPrefix(target, prefix)
	}
	if !inside {
		return "", fmt.Errorf("archive entry escapes the destination: %s", name)
	}
	return target, nil
}

// safeJoinFS is safeJoinSlash for local filesystem paths.
func safeJoinFS(dest, name string) (string, error) {
	cleanDest := filepath.Clean(dest)
	target := filepath.Clean(filepath.Join(cleanDest, name))
	rel, err := filepath.Rel(cleanDest, target)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry escapes the destination: %s", name)
	}
	return target, nil
}

func validateRemoteName(name string) error {
	if name == "" || name == "." || name == ".." || path.Base(name) != name {
		return fmt.Errorf("new name must be a single path component")
	}
	return nil
}

// archiveFileMode reduces an archive-declared mode to plain permission bits.
// A setuid or setgid bit from an untrusted archive must never survive
// extraction; a header with no permission bits at all falls back.
func archiveFileMode(mode, fallback fs.FileMode) fs.FileMode {
	perm := mode.Perm()
	if perm == 0 {
		return fallback.Perm()
	}
	return perm
}

// archiveModeFromHeader is archiveFileMode for a tar header's int64 mode. The
// permission bits are masked off the int64 before the conversion, so a header
// with a nonsense mode cannot wrap into something else.
func archiveModeFromHeader(mode int64, fallback fs.FileMode) fs.FileMode {
	return archiveFileMode(fs.FileMode(mode&0o777), fallback)
}

// declaredSize converts a zip header's uncompressed size to the signed size
// the bounded readers take. A declaration that does not fit is not a size any
// real entry has, so it is reported as invalid rather than wrapping negative.
func declaredSize(size uint64) (int64, error) {
	if size > math.MaxInt64 {
		return 0, fmt.Errorf("archive entry declares an implausible size (%d bytes)", size)
	}
	return int64(size), nil
}

// copyBounded copies exactly declared bytes from src and rejects a mismatch.
// archiveBudget separately caps attacker-controlled declared sizes.
func copyBounded(dst io.Writer, src io.Reader, declared int64) error {
	r, err := newExactSizeReader(src, declared)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, r)
	return err
}
