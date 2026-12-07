package cpanel_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

func TestUAPIQuotedStatus(t *testing.T) {
	routes := probeRoutes()
	routes[routeListDomains] = `{"status":"1","data":{"main_domain":"example.com"}}`
	probe, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, "example.com", probe.MainDomain)
}

// TestProbeNeverInfersAnEnabledFeature covers every has_feature reply that
// carries no number. None of them may report the Backup feature as enabled.
//
// This test previously asserted the opposite for status 1: it read a
// successful call with a null payload as "enabled", on the reading that the
// status was itself the answer. A live cPanel disproved that on 2026-09-08 --
// it answers status 1 with a null payload for a feature the account does not
// have -- and the old reading let such an account probe ready and then fail
// with no archive.
func TestProbeNeverInfersAnEnabledFeature(t *testing.T) {
	for _, status := range []string{"1", "0", `"1"`, `"0"`} {
		t.Run(status, func(t *testing.T) {
			routes := probeRoutes()
			routes[routeHasFeature] = `{"status":` + status + `,"data":null,"errors":null}`
			probe, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
			require.NoError(t, err)
			require.Equal(t, cpanel.FeatureOff, probe.BackupFeature,
				"only a number in data may report the feature as enabled")
		})
	}
}

func TestProbePropagatesFeatureAuthFailure(t *testing.T) {
	routes := probeRoutes()
	delete(routes, routeHasFeature)
	_, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
	require.ErrorIs(t, err, cpanel.ErrTokenRejected)
}

func TestProbeRejectsInvalidQuota(t *testing.T) {
	for _, field := range []string{"megabytes_used", "megabyte_limit"} {
		for _, value := range []string{`null`, `"garbage"`, `"NaN"`, `"+Inf"`, `-1`} {
			t.Run(field+value, func(t *testing.T) {
				fields := map[string]string{"megabytes_used": "512", "megabyte_limit": "1024"}
				fields[field] = value
				routes := probeRoutes()
				routes[routeQuota] = fmt.Sprintf(`{"status":1,"data":{"megabytes_used":%s,"megabyte_limit":%s}}`, fields["megabytes_used"], fields["megabyte_limit"])
				_, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
				require.Error(t, err, "invalid quota must not become unused or unlimited")
			})
		}
	}
}

func TestProbeRequiresMainDomain(t *testing.T) {
	for _, data := range []string{`null`, `{}`, `{"main_domain":""}`} {
		routes := probeRoutes()
		routes[routeListDomains] = `{"status":1,"data":` + data + `}`
		_, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
		require.Error(t, err)
	}
}

func TestBackupRequiresPositiveIntegerPID(t *testing.T) {
	for _, pid := range []string{`null`, `0`, `-1`, `1.5`, `"no pid"`, `{}`, `true`, `9223372036854775808`} {
		t.Run(pid, func(t *testing.T) {
			c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":[]}`, routeFullBackup: `{"status":1,"data":{"pid":` + pid + `}}`}))
			_, err := c.StartFullBackupToHomedir(t.Context())
			require.Error(t, err)
		})
	}
	c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":[]}`, routeFullBackup: `{"status":1,"data":{"pid":"12345"}}`}))
	pid, err := c.StartFullBackupToHomedir(t.Context())
	require.NoError(t, err)
	require.Equal(t, "12345", pid.PID)
}

func TestArchiveRejectsInvalidMetadata(t *testing.T) {
	for _, tc := range []struct{ name, size, mtime string }{
		{"missing size", "null", "1000"}, {"negative size", "-1", "1000"}, {"fractional size", "1.5", "1000"},
		{"overflow size", "9223372036854775808", "1000"}, {"nan size", `"NaN"`, "1000"},
		{"missing mtime", "10", "null"}, {"invalid mtime", "10", `"bad"`}, {"nan mtime", "10", `"NaN"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: fmt.Sprintf(`{"status":1,"data":[{"file":"backup-current.tar.gz","type":"file","size":%s,"mtime":%s},{"file":"backup-old.tar.gz","type":"file","size":10,"mtime":1}]}`, tc.size, tc.mtime)}))
			_, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
			require.Error(t, err, "do not silently fall back to an older archive")
		})
	}
}

func TestArchiveSizePreservesIntegerPrecision(t *testing.T) {
	c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":[{"file":"backup-current.tar.gz","type":"file","size":"9007199254740993","mtime":"2000"}]}`}))
	archive, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
	require.NoError(t, err)
	require.Equal(t, int64(9007199254740993), archive.Size)
}

func TestArchiveRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{`backup-../../elsewhere.tar.gz`, `backup-\r\nDELE site.tar.gz`, `backup-\u0000.tar.gz`} {
		c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: fmt.Sprintf(`{"status":1,"data":[{"file":"%s","type":"file","size":10,"mtime":1000}]}`, name)}))
		_, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
		require.Error(t, err)
	}
}

func TestNewUAPIClientRejectsMalformedEndpoint(t *testing.T) {
	for _, host := range []string{"source.example/path", "source.example?query", "source.example#fragment", "source.example@other.example", "source.example:2083", "source example"} {
		_, err := cpanel.NewUAPIClient(cpanel.UAPIConfig{Host: host, Username: "bob", Token: "secret"})
		require.Error(t, err)
	}
	for _, port := range []int{-1, 65536} {
		_, err := cpanel.NewUAPIClient(cpanel.UAPIConfig{Host: "source.example", Port: port, Username: "bob", Token: "secret"})
		require.Error(t, err)
	}
}

func TestProbeRecordsUninstalledFeatureAsUnknown(t *testing.T) {
	routes := probeRoutes()
	routes[routeHasFeature] = `{"status":null,"data":null,"errors":null}`
	probe, err := clientFor(t, fakeUAPI(t, routes)).Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, cpanel.FeatureUnknown, probe.BackupFeature)
}

func TestArchiveReadsGroupedFileListing(t *testing.T) {
	f := fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":{"files":[{"file":"backup-current.tar.gz","type":"file","size":"10","mtime":"2000"}],"dirs":[]}}`})
	archive, err := clientFor(t, f).FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
	require.NoError(t, err)
	require.Equal(t, "backup-current.tar.gz", archive.Name)
	require.Equal(t, ".", f.callTo(t, routeListFiles).params.Get("dir"), "Fileman paths are relative to the home; slash names the filesystem root")
}

func TestArchiveRejectsAmbiguousNewestAndWaitsForNonemptyArchive(t *testing.T) {
	for _, entries := range []string{
		`[{"file":"backup-a.tar.gz","type":"file","size":10,"mtime":2000},{"file":"backup-b.tar.gz","type":"file","size":10,"mtime":2000}]`,
		`[{"file":"backup-a.tar.gz","type":"file","size":0,"mtime":2000}]`,
	} {
		c := clientFor(t, fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":` + entries + `}`}))
		_, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
		require.Error(t, err)
	}
}

func TestBackupPollExcludesThePreexistingSnapshot(t *testing.T) {
	old := `{"file":"backup-old.tar.gz","type":"file","size":10,"mtime":5000}`
	f := fakeUAPI(t, map[string]string{
		routeListFiles:  `{"status":1,"data":[` + old + `]}`,
		routeFullBackup: `{"status":1,"data":{"pid":"12345"}}`,
	})
	c := clientFor(t, f)
	request, err := c.StartFullBackupToHomedir(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"backup-old.tar.gz"}, request.ExistingArchives)
	calls := f.recorded()
	require.Len(t, calls, 2)
	require.Equal(t, routeListFiles, calls[0].path, "capture the baseline before starting the asynchronous backup")
	require.Equal(t, routeFullBackup, calls[1].path)
	_, err = c.FindBackupArchive(t.Context(), request)
	require.ErrorIs(t, err, cpanel.ErrBackupArchiveNotReady, "last week's archive cannot complete this request")

	// A fresh client can resume polling with the saved request. Even if the
	// source clock moved backwards, a new filename wins over the snapshot.
	resumed := clientFor(t, fakeUAPI(t, map[string]string{
		routeListFiles: `{"status":1,"data":[` + old + `,{"file":"backup-new.tar.gz","type":"file","size":20,"mtime":1000}]}`,
	}))
	archive, err := resumed.FindBackupArchive(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, "backup-new.tar.gz", archive.Name)
	require.Equal(t, int64(20), archive.Size)
}

func TestBackupDoesNotStartWhenTheSnapshotFails(t *testing.T) {
	f := fakeUAPI(t, map[string]string{routeFullBackup: `{"status":1,"data":{"pid":12345}}`})
	_, err := clientFor(t, f).StartFullBackupToHomedir(t.Context())
	require.ErrorIs(t, err, cpanel.ErrTokenRejected)
	calls := f.recorded()
	require.Len(t, calls, 1)
	require.Equal(t, routeListFiles, calls[0].path)
}

func TestArchiveRequiresABackupRequest(t *testing.T) {
	f := fakeUAPI(t, map[string]string{})
	c := clientFor(t, f)
	for _, request := range []*cpanel.BackupRequest{nil, {}} {
		_, err := c.FindBackupArchive(t.Context(), request)
		require.Error(t, err)
	}
	require.Empty(t, f.recorded())
}

func TestAddFTPDoesNotExposeTheMintedPassword(t *testing.T) {
	c := clientFor(t, fakeUAPI(t, map[string]string{routeAddFTP: `{"status":0,"errors":["Password ftp-secret was rejected; token TOKENVALUE"]}`}))
	err := c.AddFTP(t.Context(), "mig", "ftp-secret")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "ftp-secret")
	require.NotContains(t, err.Error(), "TOKENVALUE")
}
