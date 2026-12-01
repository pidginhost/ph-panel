package cpanel

import (
	"archive/tar"
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArchivePathsRejectTraversal(t *testing.T) {
	for _, name := range []string{"../mysql/db.sql", "/mysql/db.sql", `\mysql\db.sql`, "a/../mysql/db.sql", `a\..\mysql\db.sql`, "homedir/public_html/../../etc/passwd", "mysql/db\x00.sql"} {
		t.Run(name, func(t *testing.T) {
			_, ok := cleanArchivePath(name)
			require.False(t, ok)
			_, ok = cleanTransferRelPath(name)
			require.False(t, ok)
		})
	}
}

func TestArchivePathNormalization(t *testing.T) {
	for _, name := range []string{"./cpmove/mysql/db.sql", "cpmove//mysql/./db.sql", `cpmove\mysql\db.sql`} {
		got, ok := cleanArchivePath(name)
		require.True(t, ok)
		require.Equal(t, "cpmove/mysql/db.sql", got)
	}
}

func TestParseRejectsAmbiguousDatabaseMembers(t *testing.T) {
	for _, other := range []string{"mysql/bob_wp.sql", "another/mysql/bob_wp.sql", "../mysql/bob_wp.sql", "/mysql/bob_wp.sql", "cpmove/./mysql/bob_wp.sql"} {
		t.Run(other, func(t *testing.T) {
			var body bytes.Buffer
			tw := tar.NewWriter(&body)
			for _, name := range []string{other, "cpmove/mysql/bob_wp.sql"} {
				require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Typeflag: tar.TypeReg}))
			}
			require.NoError(t, tw.Close())
			_, err := parseTar(bytes.NewReader(body.Bytes()))
			require.Error(t, err, "two members must not choose one database dump by archive order")
		})
	}
}

func TestParseRejectsLinkedDatabaseShadow(t *testing.T) {
	for _, entry := range []struct {
		kind byte
		name string
	}{
		{tar.TypeSymlink, "mysql/bob_wp.sql"},
		{tar.TypeLink, "mysql/bob_wp.sql"},
		{tar.TypeDir, "mysql/bob_wp.sql/"},
	} {
		var body bytes.Buffer
		tw := tar.NewWriter(&body)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: entry.name, Typeflag: entry.kind, Linkname: "homedir/payload.sql"}))
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "cpmove/mysql/bob_wp.sql", Typeflag: tar.TypeReg, Mode: 0o600}))
		require.NoError(t, tw.Close())
		_, err := parseTar(bytes.NewReader(body.Bytes()))
		require.Error(t, err, "a link must not shadow the regular dump the parser selected")
	}
}

func TestParseRejectsDumpNamesTheNodeCannotMatch(t *testing.T) {
	for _, name := range []string{"./cpmove/mysql/bob_wp.sql", `cpmove\mysql\bob_wp.sql`, "cpmove/mysql/./bob_wp.sql", "mysql/bob_wp.sql "} {
		_, err := Parse(bytes.NewReader(buildArchive(t, map[string]string{name: "dump"})))
		require.Error(t, err, "a normalized plan must not promise a dump the node cannot find")
	}
}

func TestParseDoesNotTreatHomedirAsArchiveWrapper(t *testing.T) {
	plan, err := Parse(bytes.NewReader(buildArchive(t, map[string]string{"homedir/mysql/bob_fixture.sql": "fixture"})))
	require.NoError(t, err)
	require.Empty(t, plan.Databases)
}
