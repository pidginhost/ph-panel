package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

func TestDispatch_UnknownCommand(t *testing.T) {
	err := dispatch("does-not-exist", nil)
	if err == nil {
		t.Fatal("unknown command must return an error")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_HelpAliases(t *testing.T) {
	for _, c := range []string{"help", "-h", "--help"} {
		if err := dispatch(c, nil); err != nil {
			t.Errorf("%s should not error, got %v", c, err)
		}
	}
}

func TestDispatch_Info_RejectsExtraArgs(t *testing.T) {
	err := dispatch("info", []string{"unexpected"})
	if err == nil {
		t.Fatal("info with extra args must error")
	}
	if !strings.Contains(err.Error(), "no arguments") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRunImportCpanel_RequiresArchive(t *testing.T) {
	err := runImportCpanel(nil)
	if err == nil {
		t.Fatal("import-cpanel without --archive must error")
	}
	if !strings.Contains(err.Error(), "--archive") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRunImportCpanel_RejectsExtraArgs(t *testing.T) {
	err := runImportCpanel([]string{"--archive", "backup.tar.gz", "extra"})
	if err == nil {
		t.Fatal("import-cpanel with extra positional args must error")
	}
	if !strings.Contains(err.Error(), "no positional arguments") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRunImportCpanel_JSONReadsArchiveOnly(t *testing.T) {
	archive := writeCpanelArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":              "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/userdata/main":        "main_domain: example.com\n",
		"cpmove-jdoe/userdata/example.com": "documentroot: /home/jdoe/public_html\n",
	})

	output := captureStdout(t, func() error {
		return runImportCpanel([]string{"--archive", archive, "--json"})
	})
	if !strings.Contains(output, `"username": "jdoe"`) {
		t.Fatalf("JSON output missing username: %s", output)
	}
	if !strings.Contains(output, `"document_root": "public_html"`) {
		t.Fatalf("JSON output missing relative document root: %s", output)
	}
}

func TestPrintImportTransferOutcomeJSONIsSingleDocument(t *testing.T) {
	output := captureStdout(t, func() error {
		return printImportTransferOutcome(
			&cpanel.ImportResult{
				Apply:    true,
				Actions:  []cpanel.Action{},
				Warnings: []string{},
				Summary:  map[string]int{"create": 1},
			},
			&cpanel.TransferOutcome{
				Actions: []cpanel.Action{{Kind: "docroot", Name: "public_html", Status: "ok"}},
			},
			true,
		)
	})

	dec := json.NewDecoder(strings.NewReader(output))
	var got struct {
		Import   *cpanel.ImportResult    `json:"import"`
		Transfer *cpanel.TransferOutcome `json:"transfer"`
	}
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, output)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("output contains more than one JSON document: %q", output)
	}
	if got.Import == nil || got.Import.Summary["create"] != 1 {
		t.Fatalf("import summary = %#v", got.Import)
	}
	if got.Transfer == nil || len(got.Transfer.Actions) != 1 {
		t.Fatalf("transfer actions = %#v", got.Transfer)
	}
}

func TestDispatch_IssueToken_MissingNodeID(t *testing.T) {
	err := dispatch("issue-token", nil)
	if err == nil {
		t.Fatal("issue-token without node-id must error")
	}
	if !strings.Contains(err.Error(), "node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_IssueToken_BadNodeID(t *testing.T) {
	err := dispatch("issue-token", []string{"not-a-uuid"})
	if err == nil {
		t.Fatal("issue-token with bad uuid must error")
	}
	if !strings.Contains(err.Error(), "parse node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_Bootstrap_MissingToken(t *testing.T) {
	// Valid UUID but no --token flag.
	err := dispatch("bootstrap", []string{"00000000-0000-0000-0000-000000000000"})
	if err == nil {
		t.Fatal("bootstrap without --token must error")
	}
	if !strings.Contains(err.Error(), "--token") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseBootstrapArgsAcceptsDocumentedFlagOrder(t *testing.T) {
	nodeID, token, err := parseBootstrapArgs([]string{
		"00000000-0000-0000-0000-000000000000",
		"--token",
		"secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nodeID != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("unexpected node id: %s", nodeID)
	}
	if token != "secret" {
		t.Fatalf("unexpected token: %s", token)
	}
}

func TestParseBootstrapArgsAcceptsFlagFirst(t *testing.T) {
	nodeID, token, err := parseBootstrapArgs([]string{
		"--token=secret",
		"00000000-0000-0000-0000-000000000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nodeID != "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("unexpected node id: %s", nodeID)
	}
	if token != "secret" {
		t.Fatalf("unexpected token: %s", token)
	}
}

func writeCpanelArchive(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cpmove-jdoe.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close archive: %v", err)
	}
	return path
}

func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	runErr := fn()
	if closeErr := w.Close(); closeErr != nil {
		t.Fatalf("close stdout pipe writer: %v", closeErr)
	}
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read stdout: %v", readErr)
	}
	if closeErr := r.Close(); closeErr != nil {
		t.Fatalf("close stdout pipe reader: %v", closeErr)
	}
	if runErr != nil {
		t.Fatalf("run command: %v", runErr)
	}
	return string(out)
}

func TestDispatch_VerifyAgentMTLS_MissingNodeID(t *testing.T) {
	err := dispatch("verify-agent-mtls", nil)
	if err == nil {
		t.Fatal("verify-agent-mtls without node-id must error")
	}
	if !strings.Contains(err.Error(), "node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyAgentMTLS_BadNodeID(t *testing.T) {
	err := dispatch("verify-agent-mtls", []string{"not-a-uuid"})
	if err == nil {
		t.Fatal("verify-agent-mtls with bad uuid must error")
	}
	if !strings.Contains(err.Error(), "parse node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_TenantLifecycleSmoke_MissingNodeID(t *testing.T) {
	err := dispatch("tenant-lifecycle-smoke", nil)
	if err == nil {
		t.Fatal("tenant-lifecycle-smoke without --node-id must error")
	}
	if !strings.Contains(err.Error(), "--node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_TenantLifecycleSmoke_BadNodeID(t *testing.T) {
	err := dispatch("tenant-lifecycle-smoke", []string{"--node-id", "not-a-uuid", "--yes"})
	if err == nil {
		t.Fatal("tenant-lifecycle-smoke with bad node uuid must error")
	}
	if !strings.Contains(err.Error(), "parse node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyControlPlane_MissingNodeID(t *testing.T) {
	err := dispatch("verify-control-plane", nil)
	if err == nil {
		t.Fatal("verify-control-plane without --node-id must error")
	}
	if !strings.Contains(err.Error(), "--node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyControlPlane_BadNodeID(t *testing.T) {
	err := dispatch("verify-control-plane", []string{"--node-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("verify-control-plane with bad node uuid must error")
	}
	if !strings.Contains(err.Error(), "parse node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyControlPlane_InvalidHeartbeatWindow(t *testing.T) {
	err := dispatch("verify-control-plane", []string{
		"--node-id", "00000000-0000-0000-0000-000000000000",
		"--heartbeat-window", "0s",
	})
	if err == nil {
		t.Fatal("verify-control-plane with zero heartbeat window must error")
	}
	if !strings.Contains(err.Error(), "--heartbeat-window") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyControlPlane_InvalidEventSince(t *testing.T) {
	err := dispatch("verify-control-plane", []string{
		"--node-id", "00000000-0000-0000-0000-000000000000",
		"--event-since", "0s",
	})
	if err == nil {
		t.Fatal("verify-control-plane with zero event lookback must error")
	}
	if !strings.Contains(err.Error(), "--event-since") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_VerifyControlPlane_SkipsEventSinceValidationWhenEventDisabled(t *testing.T) {
	err := dispatch("verify-control-plane", []string{
		"--node-id", "00000000-0000-0000-0000-000000000000",
		"--require-event", "none",
		"--event-since", "0s",
	})
	if err == nil {
		t.Fatal("verify-control-plane should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--event-since") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

func TestDispatch_FileAppSmoke_MissingAccountID(t *testing.T) {
	err := dispatch("file-app-smoke", nil)
	if err == nil {
		t.Fatal("file-app-smoke without --account-id must error")
	}
	if !strings.Contains(err.Error(), "--account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_FileAppSmoke_BadAccountID(t *testing.T) {
	err := dispatch("file-app-smoke", []string{"--account-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("file-app-smoke with bad account uuid must error")
	}
	if !strings.Contains(err.Error(), "parse account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_FileAppSmoke_RejectsUnsafePath(t *testing.T) {
	err := dispatch("file-app-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--path", "../release-smoke.txt",
	})
	if err == nil {
		t.Fatal("file-app-smoke with unsafe path must error")
	}
	if !strings.Contains(err.Error(), "--path") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_MissingAccountID(t *testing.T) {
	err := dispatch("web-runtime-smoke", nil)
	if err == nil {
		t.Fatal("web-runtime-smoke without --account-id must error")
	}
	if !strings.Contains(err.Error(), "--account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_BadAccountID(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{"--account-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("web-runtime-smoke with bad account uuid must error")
	}
	if !strings.Contains(err.Error(), "parse account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_MissingURL(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
	})
	if err == nil {
		t.Fatal("web-runtime-smoke without --url must error")
	}
	if !strings.Contains(err.Error(), "--url") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_RejectsUnsupportedURLScheme(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--url", "ftp://example.com",
	})
	if err == nil {
		t.Fatal("web-runtime-smoke with unsupported URL scheme must error")
	}
	if !strings.Contains(err.Error(), "--url") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_RejectsUnsafePath(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--url", "http://127.0.0.1",
		"--path", "../probe.php",
	})
	if err == nil {
		t.Fatal("web-runtime-smoke with unsafe path must error")
	}
	if !strings.Contains(err.Error(), "--path") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_WebRuntimeSmoke_AllowsValidArguments(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--url", "http://127.0.0.1",
		"--path", "phpanel-web-runtime-smoke.php",
	})
	if err == nil {
		t.Fatal("web-runtime-smoke should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--url") || strings.Contains(err.Error(), "--path") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

// Tenant vhosts deny dotfiles, so a dot-prefixed probe can never pass.
func TestDispatch_WebRuntimeSmoke_RejectsDotfilePath(t *testing.T) {
	err := dispatch("web-runtime-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--url", "http://127.0.0.1",
		"--path", ".phpanel-web-runtime-smoke.php",
	})
	if err == nil || !strings.Contains(err.Error(), "dotfiles") {
		t.Fatalf("dot-prefixed probe path must be rejected, got %v", err)
	}
}

func TestWebRuntimeSmokeAgentPath(t *testing.T) {
	tests := []struct {
		name         string
		accountHome  string
		documentRoot string
		want         string
	}{
		{name: "default document root", accountHome: "/home/alice", documentRoot: "", want: "public_html/probe.php"},
		{name: "relative document root", accountHome: "/home/alice", documentRoot: "sites/app", want: "sites/app/probe.php"},
		{name: "absolute under home", accountHome: "/home/alice", documentRoot: "/home/alice/public_html", want: "public_html/probe.php"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := webRuntimeSmokeAgentPath(tt.accountHome, tt.documentRoot, "probe.php")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("path mismatch: got %q want %q", got, tt.want)
			}
		})
	}
}

func TestWebRuntimeSmokeAgentPathRejectsUnsafeRoots(t *testing.T) {
	for _, root := range []string{"../public_html", "/srv/www"} {
		if _, err := webRuntimeSmokeAgentPath("/home/alice", root, "probe.php"); err == nil {
			t.Fatalf("document root %q should be rejected", root)
		}
	}
}

func TestDispatch_DatabaseAppSmoke_MissingAccountID(t *testing.T) {
	err := dispatch("database-app-smoke", nil)
	if err == nil {
		t.Fatal("database-app-smoke without --account-id must error")
	}
	if !strings.Contains(err.Error(), "--account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DatabaseAppSmoke_BadAccountID(t *testing.T) {
	err := dispatch("database-app-smoke", []string{"--account-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("database-app-smoke with bad account uuid must error")
	}
	if !strings.Contains(err.Error(), "parse account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DatabaseAppSmoke_RejectsUnsupportedEngine(t *testing.T) {
	err := dispatch("database-app-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--engine", "sqlite",
	})
	if err == nil {
		t.Fatal("database-app-smoke with unsupported engine must error")
	}
	if !strings.Contains(err.Error(), "--engine") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DatabaseAppSmoke_RejectsUnsafeNamePrefix(t *testing.T) {
	err := dispatch("database-app-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--name-prefix", "1bad",
	})
	if err == nil {
		t.Fatal("database-app-smoke with unsafe name prefix must error")
	}
	if !strings.Contains(err.Error(), "--name-prefix") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGenerateSelfSignedDomainCert(t *testing.T) {
	certPEM, keyPEM, expiresAt, issuer, fingerprint, err := generateSelfSignedDomainCert("example.test", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("generate cert: %v", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("certificate PEM not encoded")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	if cert.Subject.CommonName != "example.test" {
		t.Fatalf("common name = %q", cert.Subject.CommonName)
	}
	if len(cert.DNSNames) != 1 || cert.DNSNames[0] != "example.test" {
		t.Fatalf("DNSNames = %v", cert.DNSNames)
	}
	if !cert.NotAfter.Equal(expiresAt) {
		t.Fatalf("expiresAt mismatch: cert=%s returned=%s", cert.NotAfter, expiresAt)
	}
	if issuer == "" {
		t.Fatalf("issuer must be recorded")
	}
	if !strings.HasPrefix(fingerprint, "sha256:") {
		t.Fatalf("fingerprint = %q", fingerprint)
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil || keyBlock.Type != "RSA PRIVATE KEY" {
		t.Fatalf("key PEM not encoded")
	}
}

func TestValidateMailSmokeLocalPart(t *testing.T) {
	for _, value := range []string{"__smoketest", "probe-1", "probe.one"} {
		if err := validateMailSmokeLocalPart(value); err != nil {
			t.Fatalf("%q should be valid: %v", value, err)
		}
	}
	for _, value := range []string{"", "bad/name", "bad@name"} {
		if err := validateMailSmokeLocalPart(value); err == nil {
			t.Fatalf("%q should be rejected", value)
		}
	}
}

func TestDispatch_RuntimeSwitchSmoke_MissingAccountID(t *testing.T) {
	err := dispatch("runtime-switch-smoke", nil)
	if err == nil {
		t.Fatal("runtime-switch-smoke without --account-id must error")
	}
	if !strings.Contains(err.Error(), "--account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeSwitchSmoke_BadAccountID(t *testing.T) {
	err := dispatch("runtime-switch-smoke", []string{"--account-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("runtime-switch-smoke with bad account uuid must error")
	}
	if !strings.Contains(err.Error(), "parse account-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeSwitchSmoke_MissingRuntimeName(t *testing.T) {
	err := dispatch("runtime-switch-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--version", "8.4",
	})
	if err == nil {
		t.Fatal("runtime-switch-smoke without --runtime must error")
	}
	if !strings.Contains(err.Error(), "--runtime") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeSwitchSmoke_MissingRuntimeVersion(t *testing.T) {
	err := dispatch("runtime-switch-smoke", []string{
		"--account-id", "00000000-0000-0000-0000-000000000000",
		"--runtime", "php",
	})
	if err == nil {
		t.Fatal("runtime-switch-smoke without --version must error")
	}
	if !strings.Contains(err.Error(), "--version") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeCatalogSmoke_MissingNodeID(t *testing.T) {
	err := dispatch("runtime-catalog-smoke", nil)
	if err == nil {
		t.Fatal("runtime-catalog-smoke without --node-id must error")
	}
	if !strings.Contains(err.Error(), "--node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeCatalogSmoke_BadNodeID(t *testing.T) {
	err := dispatch("runtime-catalog-smoke", []string{"--node-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("runtime-catalog-smoke with bad node uuid must error")
	}
	if !strings.Contains(err.Error(), "parse node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeCatalogSmoke_RejectsUnsafeName(t *testing.T) {
	err := dispatch("runtime-catalog-smoke", []string{
		"--node-id", "00000000-0000-0000-0000-000000000000",
		"--name", "php",
	})
	if err == nil {
		t.Fatal("runtime-catalog-smoke with unsafe runtime name must error")
	}
	if !strings.Contains(err.Error(), "--name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_RuntimeCatalogSmoke_RejectsUnsafeLabel(t *testing.T) {
	err := dispatch("runtime-catalog-smoke", []string{
		"--node-id", "00000000-0000-0000-0000-000000000000",
		"--label", "prod",
	})
	if err == nil {
		t.Fatal("runtime-catalog-smoke with unsafe label must error")
	}
	if !strings.Contains(err.Error(), "--label") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_MissingDomainID(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", nil)
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke without --domain-id must error")
	}
	if !strings.Contains(err.Error(), "--domain-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_BadDomainID(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{"--domain-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke with bad domain uuid must error")
	}
	if !strings.Contains(err.Error(), "parse domain-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_RequiresDNSNodeByDefault(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke without --dns-node-id must error by default")
	}
	if !strings.Contains(err.Error(), "--dns-node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_AllowsSkippingDNSNode(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-dns=false",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--dns-node-id") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_RejectsBadSSLMode(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-dns=false",
		"--require-ssl-mode", "manual",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke with unsupported ssl mode must error")
	}
	if !strings.Contains(err.Error(), "--require-ssl-mode") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_AllowsCustomSSLMode(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-dns=false",
		"--require-ssl-mode", "custom",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--require-ssl-mode") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_InvalidRenewalEventSince(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-dns=false",
		"--require-renewal-event=true",
		"--renewal-event-since", "0s",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke with zero renewal event lookback must error")
	}
	if !strings.Contains(err.Error(), "--renewal-event-since") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DomainDNSSSLSmoke_SkipsRenewalEventSinceValidationWhenDisabled(t *testing.T) {
	err := dispatch("domain-dns-ssl-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-dns=false",
		"--require-renewal-event=false",
		"--renewal-event-since", "0s",
	})
	if err == nil {
		t.Fatal("domain-dns-ssl-smoke should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--renewal-event-since") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

func TestDomainRenewalEventMatchesDomain(t *testing.T) {
	now := mustParseTime(t, "2026-05-10T12:00:00Z")
	event := domainRenewalEvent{
		metadata: map[string]string{
			"domains":    "[example.com www.example.com]",
			"expires_at": "2026-08-10T12:00:00Z",
		},
	}
	if !domainRenewalEventMatches(event, "example.com", now) {
		t.Fatal("expected matching ACME renewal event")
	}
	if !domainRenewalEventMatches(event, "www.example.com", now) {
		t.Fatal("expected matching SAN renewal event")
	}
	if domainRenewalEventMatches(event, "ample.com", now) {
		t.Fatal("partial domain names must not match")
	}
}

func TestDomainRenewalEventMatchesDomainRejectsNonDomainRenewals(t *testing.T) {
	now := mustParseTime(t, "2026-05-10T12:00:00Z")
	cases := []domainRenewalEvent{
		{metadata: map[string]string{"expires_at": "2026-08-10T12:00:00Z"}},
		{metadata: map[string]string{"domains": "[example.com]"}},
		{metadata: map[string]string{"domains": "[example.com]", "expires_at": "not-a-time"}},
		{metadata: map[string]string{"domains": "[example.com]", "expires_at": "2026-05-10T11:00:00Z"}},
	}
	for i, event := range cases {
		if domainRenewalEventMatches(event, "example.com", now) {
			t.Fatalf("case %d should not match", i)
		}
	}
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestDispatch_DNSRecordLifecycleSmoke_MissingDomainID(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", nil)
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke without --domain-id must error")
	}
	if !strings.Contains(err.Error(), "--domain-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSRecordLifecycleSmoke_BadDomainID(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", []string{"--domain-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke with bad domain uuid must error")
	}
	if !strings.Contains(err.Error(), "parse domain-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSRecordLifecycleSmoke_RequiresDNSNodeByDefault(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
	})
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke without --dns-node-id must error by default")
	}
	if !strings.Contains(err.Error(), "--dns-node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSRecordLifecycleSmoke_AllowsSkippingZoneHealth(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-zone-health=false",
	})
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke should reach dependency loading after argument validation")
	}
	if strings.Contains(err.Error(), "--dns-node-id") {
		t.Errorf("unexpected argument validation error: %v", err)
	}
}

func TestDispatch_DNSRecordLifecycleSmoke_RejectsUnsafeRecordName(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-zone-health=false",
		"--record-name", "www",
	})
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke with unsafe record name must error")
	}
	if !strings.Contains(err.Error(), "--record-name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSRecordLifecycleSmoke_RejectsInvalidTTL(t *testing.T) {
	err := dispatch("dns-record-lifecycle-smoke", []string{
		"--domain-id", "00000000-0000-0000-0000-000000000000",
		"--require-zone-health=false",
		"--ttl", "0",
	})
	if err == nil {
		t.Fatal("dns-record-lifecycle-smoke with invalid ttl must error")
	}
	if !strings.Contains(err.Error(), "--ttl") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSZoneLifecycleSmoke_MissingDNSNodeID(t *testing.T) {
	err := dispatch("dns-zone-lifecycle-smoke", nil)
	if err == nil {
		t.Fatal("dns-zone-lifecycle-smoke without --dns-node-id must error")
	}
	if !strings.Contains(err.Error(), "--dns-node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSZoneLifecycleSmoke_BadDNSNodeID(t *testing.T) {
	err := dispatch("dns-zone-lifecycle-smoke", []string{"--dns-node-id", "not-a-uuid"})
	if err == nil {
		t.Fatal("dns-zone-lifecycle-smoke with bad DNS node uuid must error")
	}
	if !strings.Contains(err.Error(), "parse dns-node-id") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSZoneLifecycleSmoke_RejectsUnsafeZone(t *testing.T) {
	err := dispatch("dns-zone-lifecycle-smoke", []string{
		"--dns-node-id", "00000000-0000-0000-0000-000000000000",
		"--zone", "example.com",
	})
	if err == nil {
		t.Fatal("dns-zone-lifecycle-smoke with unsafe zone must error")
	}
	if !strings.Contains(err.Error(), "--zone") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDispatch_DNSZoneLifecycleSmoke_RejectsInvalidTTL(t *testing.T) {
	err := dispatch("dns-zone-lifecycle-smoke", []string{
		"--dns-node-id", "00000000-0000-0000-0000-000000000000",
		"--ttl", "0",
	})
	if err == nil {
		t.Fatal("dns-zone-lifecycle-smoke with invalid ttl must error")
	}
	if !strings.Contains(err.Error(), "--ttl") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestTransferViaAgentFindsPreviouslyImportedAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL is required for integration tests")
	}
	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(t.Context()))
	userID, accountID := uuid.New(), uuid.New()
	username := "cp-retry-" + uuid.NewString()[:8]
	_, err = db.ExecContext(t.Context(), `INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $3, 'x', 'owner')`, userID, username, username+"@test.invalid")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
		require.NoError(t, err)
		_, err = db.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, userID)
		require.NoError(t, err)
	})
	_, err = db.ExecContext(t.Context(), `INSERT INTO accounts (id, user_id, reseller_id, main_domain) VALUES ($1, $2, $2, 'example.test')`, accountID, userID)
	require.NoError(t, err)
	_, err = transferViaAgent(t.Context(), db, nil, "archive.tar.gz", &cpanel.MigrationPlan{Username: username}, nil)
	require.ErrorContains(t, err, "has no node", "a transfer-only retry must resolve the existing account without reapplying")
	require.ErrorContains(t, err, accountID.String())
}
