package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"

	"github.com/stretchr/testify/require"
)

// The agent sends only cPanel's small config entries plus zero-length entries
// preserving each dump's name. Parse must still find the databases: it reads
// the entry name, never the body. If this fails, the agent's metadata filter
// has to start shipping dump bodies and the design's size guarantee is gone.
func TestParseFindsDatabasesFromZeroLengthDumpEntries(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	write := func(name, body string) {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o600,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}

	write("cpmove-bob/cp/bob", "DNS=example.com\nCONTACTEMAIL=bob@example.com\n")
	write("cpmove-bob/userdata/main", "main_domain: example.com\n")
	// Dump entries carry their name and nothing else.
	write("cpmove-bob/mysql/bob_wp.sql", "")
	write("cpmove-bob/mysql/bob_shop.sql", "")

	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	plan, err := Parse(bytes.NewReader(buf.Bytes()))
	require.NoError(t, err)

	names := make([]string, 0, len(plan.Databases))
	for _, db := range plan.Databases {
		names = append(names, db.Name)
	}
	require.ElementsMatch(t, []string{"bob_wp", "bob_shop"}, names,
		"Parse must discover databases from the dump entry name alone")
}
