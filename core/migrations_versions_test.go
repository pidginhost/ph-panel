package core

import (
	"io/fs"
	"regexp"
	"testing"
)

var migrationName = regexp.MustCompile(`^(\d+)_.+\.(up|down)\.sql$`)

// golang-migrate refuses to start when two files share a version, so two
// branches that pick the same number must fail here before they merge.
func TestMigrationVersionsAreUnique(t *testing.T) {
	entries, err := fs.ReadDir(MigrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		key := m[1] + "." + m[2]
		if prev, ok := seen[key]; ok {
			t.Errorf("migration version %s used by %s and %s", m[1], prev, e.Name())
		}
		seen[key] = e.Name()
	}
}
