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

// The agent sends each .htaccess of the home with its body, or as a bare name
// marked with the PHPANEL.omitted PAX record when it is too large or past its
// count. The marker's key and values are shared with the agent's filter
// (internal/migration/metadata.go); a marked file must read as not checked,
// never as an empty file.
func TestParseReadsTheAgentsOmittedHtaccessMark(t *testing.T) {
	archive := buildPAXArchive(t, []paxEntry{
		{name: "cpmove-bob/userdata/main", body: "main_domain: example.com\n"},
		{name: "cpmove-bob/userdata/bob/example.com", body: "documentroot: /home/bob/public_html\n"},
		{name: "cpmove-bob/homedir/public_html/.htaccess", omitted: "too-large"},
		{name: "cpmove-bob/homedir/public_html/empty/.htaccess", body: ""},
	})
	plan, err := Parse(bytes.NewReader(archive))
	require.NoError(t, err)
	require.Len(t, plan.Htaccess, 1)
	require.Equal(t, "public_html/.htaccess", plan.Htaccess[0].File)
	require.Equal(t, "not_checked", plan.Htaccess[0].Feature)
}
