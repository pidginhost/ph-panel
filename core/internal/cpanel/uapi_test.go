package cpanel_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

// recordedCall is one request the fake cPanel saw, so a test can assert on the
// arguments the panel actually sent rather than on what it meant to send.
type recordedCall struct {
	path   string
	params url.Values
	auth   string
}

type fakeCPanel struct {
	*httptest.Server
	mu    sync.Mutex
	calls []recordedCall
}

func (f *fakeCPanel) recorded() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCall(nil), f.calls...)
}

func (f *fakeCPanel) callTo(t *testing.T, path string) recordedCall {
	t.Helper()
	for _, c := range f.recorded() {
		if c.path == path {
			return c
		}
	}
	t.Fatalf("no call to %s; saw %v", path, f.recorded())
	return recordedCall{}
}

// fakeUAPI serves canned JSON per path. A path with no entry answers the way a
// cPanel with token auth answers anything outside /execute/: 403 with HTML.
func fakeUAPI(t *testing.T, routes map[string]string) *fakeCPanel {
	t.Helper()
	f := &fakeCPanel{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.calls = append(f.calls, recordedCall{path: r.URL.Path, params: r.Form, auth: r.Header.Get("Authorization")})
		f.mu.Unlock()

		body, ok := routes[r.URL.Path]
		if !ok {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><body>Token authentication allows access to UAPI or API 2 calls only.</body></html>`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(f.Close)
	return f
}

func clientFor(t *testing.T, f *fakeCPanel) *cpanel.UAPIClient {
	t.Helper()
	u, err := url.Parse(f.URL)
	require.NoError(t, err)
	port := 2083
	if p := u.Port(); p != "" {
		port = atoi(t, p)
	}
	c, err := cpanel.NewUAPIClient(cpanel.UAPIConfig{
		Host:                  u.Hostname(),
		Port:                  port,
		Username:              "bob",
		Token:                 "TOKENVALUE",
		InsecureSkipTLSVerify: true,
		// httptest binds loopback, which the SSRF guard refuses by design.
		AllowPrivateNetworks: true,
	})
	require.NoError(t, err)
	return c
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, r := range s {
		require.True(t, r >= '0' && r <= '9')
		n = n*10 + int(r-'0')
	}
	return n
}

const (
	routeListDomains = "/execute/DomainInfo/list_domains"
	routeHasFeature  = "/execute/Features/has_feature"
	routeQuota       = "/execute/Quota/get_quota_info"
	routeAddFTP      = "/execute/Ftp/add_ftp"
	routeDeleteFTP   = "/execute/Ftp/delete_ftp"
	routeFullBackup  = "/execute/Backup/fullbackup_to_homedir"
	routeListFiles   = "/execute/Fileman/list_files"
)

func probeRoutes() map[string]string {
	return map[string]string{
		routeListDomains: `{"status":1,"data":{"main_domain":"example.com"}}`,
		// The exact reply a live cPanel sends for an enabled feature,
		// captured 2026-09-08. A null payload is the account NOT having the
		// feature, so it does not belong in the happy-path fixture.
		routeHasFeature: `{"metadata":{},"status":1,"messages":null,"warnings":null,"data":1,"errors":null}`,
		routeQuota:      `{"status":1,"data":{"megabytes_used":"512.5","megabyte_limit":"1024.00","megabytes_remain":"511.50"}}`,
	}
}

func TestProbeReadsMainDomainAndBackupFeature(t *testing.T) {
	c := clientFor(t, fakeUAPI(t, probeRoutes()))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, "example.com", probe.MainDomain)
	require.Equal(t, cpanel.FeatureOn, probe.BackupFeature)
	require.InDelta(t, 512.5, probe.QuotaMBUsed, 0.001)
	require.InDelta(t, 1024.0, probe.QuotaMBLimit, 0.001)
	require.False(t, probe.QuotaUnlimited)
}

func TestProbeSendsTokenAuthorization(t *testing.T) {
	f := fakeUAPI(t, probeRoutes())
	c := clientFor(t, f)
	_, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, "cpanel bob:TOKENVALUE", f.callTo(t, routeListDomains).auth)
}

// TestProbeTreatsZeroQuotaLimitAsUnlimited: an account with no quota reports
// megabyte_limit "0.00" AND megabytes_remain "0.00". Reading remain as free
// space would refuse every unlimited account. Observed live on cluster6,
// 2026-09-05.
func TestProbeTreatsZeroQuotaLimitAsUnlimited(t *testing.T) {
	routes := probeRoutes()
	routes[routeQuota] = `{"status":1,"data":{"megabytes_used":0.22,"megabyte_limit":"0.00","megabytes_remain":"0.00"}}`
	c := clientFor(t, fakeUAPI(t, routes))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.True(t, probe.QuotaUnlimited)
	require.InDelta(t, 0.22, probe.QuotaMBUsed, 0.001)
}

// TestProbeRecordsUnknownBackupFeature: a cPanel too old to answer has_feature
// must not fail the job. The backup attempt surfaces cPanel's own error later.
func TestProbeRecordsUnknownBackupFeature(t *testing.T) {
	routes := probeRoutes()
	routes[routeHasFeature] = `{"status":0,"errors":["Function not found"]}`
	c := clientFor(t, fakeUAPI(t, routes))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, cpanel.FeatureUnknown, probe.BackupFeature)
}

func TestProbeRecordsDisabledBackupFeature(t *testing.T) {
	routes := probeRoutes()
	routes[routeHasFeature] = `{"status":0,"data":null,"errors":null}`
	c := clientFor(t, fakeUAPI(t, routes))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, cpanel.FeatureOff, probe.BackupFeature)
}

func TestProbeRejectsBadToken(t *testing.T) {
	routes := probeRoutes()
	routes[routeListDomains] = `{"status":0,"errors":["Access denied for user bob"]}`
	c := clientFor(t, fakeUAPI(t, routes))

	_, err := c.Probe(t.Context())
	require.Error(t, err)
	require.Contains(t, err.Error(), "Access denied for user bob")
}

// TestProbeReportsHTMLBodyAsAuthFailure: token auth is refused outside
// /execute/*, and the body is HTML. That must read as an authentication
// failure, not as a JSON parse error an operator cannot act on.
func TestProbeReportsHTMLBodyAsAuthFailure(t *testing.T) {
	c := clientFor(t, fakeUAPI(t, map[string]string{}))

	_, err := c.Probe(t.Context())
	require.Error(t, err)
	require.NotContains(t, strings.ToLower(err.Error()), "invalid character",
		"a JSON decoder error is not an actionable diagnosis")
	require.Contains(t, strings.ToLower(err.Error()), "token")
}

func TestProbeNeverLeaksTheTokenIntoAnError(t *testing.T) {
	routes := probeRoutes()
	routes[routeListDomains] = `{"status":0,"errors":["Access denied"]}`
	c := clientFor(t, fakeUAPI(t, routes))

	_, err := c.Probe(t.Context())
	require.Error(t, err)
	require.NotContains(t, err.Error(), "TOKENVALUE")
}

func TestAddFTPRootsTheCredentialAtTheAccountHome(t *testing.T) {
	f := fakeUAPI(t, map[string]string{routeAddFTP: `{"status":1,"data":[{"user":"mig"}]}`})
	c := clientFor(t, f)

	require.NoError(t, c.AddFTP(t.Context(), "mig", "s3cret"))

	call := f.callTo(t, routeAddFTP)
	require.Equal(t, "mig", call.params.Get("user"))
	require.Equal(t, "s3cret", call.params.Get("pass"))
	// add_ftp treats homedir as relative to the account home, and omitting it
	// drops the account into a fresh empty subdirectory where the backup is
	// not visible.
	require.Equal(t, "/", call.params.Get("homedir"))
	require.Equal(t, "0", call.params.Get("quota"))
}

// TestDeleteFTPNeverDestroysTheAccountHome is the blocking test the spec asks
// for seven times over. The credential is minted with homedir=/, so it is
// rooted at the source account's real home directory. cPanel's delete_ftp
// takes a destroy flag, and destroy=1 deletes the FTP account's home -- which
// here is the entire home directory of the live site being migrated. The two
// settings are a pair: the one that makes the credential useful is the one
// that makes the wrong revoke catastrophic, and nothing surfaces an error
// until the source account is gone.
func TestDeleteFTPNeverDestroysTheAccountHome(t *testing.T) {
	f := fakeUAPI(t, map[string]string{routeDeleteFTP: `{"status":1,"data":[]}`})
	c := clientFor(t, f)

	require.NoError(t, c.DeleteFTP(t.Context(), "mig"))

	call := f.callTo(t, routeDeleteFTP)
	require.Equal(t, "mig", call.params.Get("user"))
	require.Equal(t, "0", call.params.Get("destroy"),
		"destroy MUST be 0: destroy=1 deletes the live source account's home directory")
	// Passed explicitly rather than left to cPanel's default, because the
	// default is not ours to rely on and the failure mode is unrecoverable.
	require.True(t, call.params.Has("destroy"),
		"destroy must be sent explicitly, never left to cPanel's default")
}

func TestDeleteFTPChecksAbsenceAfterARefusal(t *testing.T) {
	for _, tc := range []struct {
		name, listing string
		absent        bool
	}{
		{"absent", `{"status":1,"data":[]}`, true},
		{"present", `{"status":1,"data":[{"user":"mig@example.com"}]}`, false},
		{"malformed", `{"status":1,"data":[{}]}`, false},
		{"unavailable", `{"status":0,"errors":["unavailable"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeUAPI(t, map[string]string{
				routeDeleteFTP:          `{"status":0,"errors":["delete refused"]}`,
				"/execute/Ftp/list_ftp": tc.listing,
			})
			err := clientFor(t, f).DeleteFTP(t.Context(), "mig")
			if tc.absent {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "delete refused")
			}
		})
	}
}

func TestStartFullBackupToHomedirReturnsThePID(t *testing.T) {
	f := fakeUAPI(t, map[string]string{routeListFiles: `{"status":1,"data":[]}`, routeFullBackup: `{"status":1,"data":{"pid":12345}}`})
	c := clientFor(t, f)

	pid, err := c.StartFullBackupToHomedir(t.Context())
	require.NoError(t, err)
	require.Equal(t, "12345", pid.PID)
}

func TestFindBackupArchiveReturnsNameAndSize(t *testing.T) {
	f := fakeUAPI(t, map[string]string{
		routeListFiles: `{"status":1,"data":[
			{"file":"public_html","type":"dir","size":4096},
			{"file":"backup-9.5.2026_11-02-33_bob.tar.gz","type":"file","size":18814,"mtime":2000},
			{"file":"notes.txt","type":"file","size":12}
		]}`,
	})
	c := clientFor(t, f)

	archive, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
	require.NoError(t, err)
	require.Equal(t, "backup-9.5.2026_11-02-33_bob.tar.gz", archive.Name)
	require.Equal(t, int64(18814), archive.Size)
}

// TestFindBackupArchiveReportsAbsence: the archive is not there yet is the
// ordinary case while cPanel is still building it, so it must be
// distinguishable from a failure rather than reported as one.
func TestFindBackupArchiveReportsAbsence(t *testing.T) {
	f := fakeUAPI(t, map[string]string{
		routeListFiles: `{"status":1,"data":[{"file":"public_html","type":"dir","size":4096}]}`,
	})
	c := clientFor(t, f)

	_, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
	require.ErrorIs(t, err, cpanel.ErrBackupArchiveNotReady)
}

// TestFindBackupArchivePicksTheNewest: a source that has been migrated before
// holds several backup archives, and restoring last week's is a silent
// data-loss bug rather than a visible failure.
func TestFindBackupArchivePicksTheNewest(t *testing.T) {
	f := fakeUAPI(t, map[string]string{
		routeListFiles: `{"status":1,"data":[
			{"file":"backup-9.1.2026_08-00-00_bob.tar.gz","type":"file","size":10,"mtime":1000},
			{"file":"backup-9.5.2026_11-02-33_bob.tar.gz","type":"file","size":20,"mtime":2000}
		]}`,
	})
	c := clientFor(t, f)

	archive, err := c.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "12345"})
	require.NoError(t, err)
	require.Equal(t, "backup-9.5.2026_11-02-33_bob.tar.gz", archive.Name)
}

func TestNewUAPIClientRejectsAPrivateHostByDefault(t *testing.T) {
	c, err := cpanel.NewUAPIClient(cpanel.UAPIConfig{
		Host: "127.0.0.1", Port: 2083, Username: "bob", Token: "t",
	})
	require.NoError(t, err)
	_, err = c.Probe(t.Context())
	require.Error(t, err, "the SSRF guard must refuse a loopback source")
}

// Features::has_feature was verified against a live cPanel server
// (account-scoped API token). The answer is in `data`
// as a number, and `status` is 1 whatever the answer:
//
//	backup (enabled)      -> {"status":1,"data":1}
//	ssh (enabled)         -> {"status":1,"data":1}
//	sqlservices (absent)  -> {"status":1,"data":null}
//	a name that does not exist -> {"status":1,"data":null}
//
// So a successful call carrying no number is cPanel saying the feature is not
// there, not cPanel being unable to answer. Reading it as "enabled" is what
// this fleet did until that run, and it let a source whose Backup feature is
// off pass validation and fail hours later with no archive.

func TestProbeReadsBackupFeatureFromDataField(t *testing.T) {
	routes := probeRoutes()
	routes[routeHasFeature] = `{"status":1,"data":1}`
	c := clientFor(t, fakeUAPI(t, routes))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, cpanel.FeatureOn, probe.BackupFeature)
}

func TestProbeReadsDisabledBackupFeatureFromDataField(t *testing.T) {
	routes := probeRoutes()
	routes[routeHasFeature] = `{"status":1,"data":0}`
	c := clientFor(t, fakeUAPI(t, routes))

	probe, err := c.Probe(t.Context())
	require.NoError(t, err)
	require.Equal(t, cpanel.FeatureOff, probe.BackupFeature,
		"data:0 means the account does not have the Backup feature")
}

// TestProbeReadsAbsentBackupFeatureAsDisabled pins the shape a live cPanel
// actually sends for a feature the account does not have. Before this the
// client read a successful call with a null payload as "the success itself was
// the answer" and reported the feature enabled, so an account that could not
// build a backup probed ready and the job failed once it was too late to tell
// the operator anything useful.
func TestProbeReadsAbsentBackupFeatureAsDisabled(t *testing.T) {
	for name, body := range map[string]string{
		"null payload":        `{"metadata":{},"status":1,"messages":null,"warnings":null,"data":null,"errors":null}`,
		"absent payload":      `{"metadata":{},"status":1,"messages":null,"warnings":null,"errors":null}`,
		"non numeric payload": `{"status":1,"data":{"unexpected":true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			routes := probeRoutes()
			routes[routeHasFeature] = body
			c := clientFor(t, fakeUAPI(t, routes))

			probe, err := c.Probe(t.Context())
			require.NoError(t, err)
			require.Equal(t, cpanel.FeatureOff, probe.BackupFeature,
				"a successful has_feature carrying no number means the feature is not there")
		})
	}
}
