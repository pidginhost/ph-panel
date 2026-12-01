package cpanel

import (
	"path"
	"strings"
)

// cleanArchivePathSegments splits an archive entry name into its components,
// refusing anything that could climb out of the tree it names.
//
// A cPanel archive is written by whoever owned the source account, so its
// entry names are attacker-controlled. Backslashes are folded to slashes
// first, and ".." is rejected before cleaning rather than after: cleaning
// resolves "a/../../b" into "../b", which still escapes, and rejecting the
// segment outright avoids reasoning about what survived.
func cleanArchivePathSegments(name string) ([]string, bool) {
	raw := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	if raw == "" || strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\x00') {
		return nil, false
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return nil, false
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return nil, false
	}
	return strings.Split(cleaned, "/"), true
}

// cleanArchivePath is cleanArchivePathSegments rejoined.
func cleanArchivePath(name string) (string, bool) {
	segs, ok := cleanArchivePathSegments(name)
	if !ok {
		return "", false
	}
	return strings.Join(segs, "/"), true
}

// cleanTransferRelPath validates a path that will be resolved under a tenant
// home, applying the same refusals as the archive-side helper.
func cleanTransferRelPath(p string) (string, bool) {
	return cleanArchivePath(p)
}

// nodeArchiveDatabase mirrors the node's raw depth-0/depth-1 matcher. Do not
// clean first: even a link or an unsafe wrapper can shadow a legitimate dump
// when the node searches the original archive rather than the parsed plan.
func nodeArchiveDatabase(name string) (DatabaseEntry, bool) {
	// The node also treats a single trailing slash as an exact prefix match.
	name = strings.TrimSuffix(name, "/")
	for depth := 0; depth < 2; depth++ {
		if dir, file, ok := strings.Cut(name, "/"); ok && !strings.Contains(file, "/") && (dir == "mysql" || dir == "psql") {
			if !strings.HasSuffix(file, ".sql") || file == ".sql" {
				return DatabaseEntry{}, false
			}
			engine := "mysql"
			if dir == "psql" {
				engine = "postgresql"
			}
			return DatabaseEntry{Name: strings.TrimSuffix(file, ".sql"), Engine: engine}, true
		}
		_, rest, ok := strings.Cut(name, "/")
		if !ok {
			break
		}
		name = rest
	}
	return DatabaseEntry{}, false
}
