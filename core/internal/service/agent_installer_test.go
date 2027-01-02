package service_test

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yaml "go.yaml.in/yaml/v4"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Checksums for phpanel-agent-tool and phpanel-cgexec. The renderer requires
// one for every binary the agent package ships, so tests about other parts
// of the script still pass valid values.
var (
	toolSHA   = strings.Repeat("b", 64)
	cgexecSHA = strings.Repeat("c", 64)
)

// Values in the formats the panel issues: bootstrap tokens and CSM secrets
// are 32 random bytes in hex, the CA fingerprint is "sha256:<hex>".
var (
	testToken       = strings.Repeat("1", 64)
	testFingerprint = "sha256:" + strings.Repeat("2", 64)
	csmWebhookHMAC  = strings.Repeat("e", 64)
	csmVerdictHMAC  = strings.Repeat("0", 64)
)

func TestRenderAgentInstaller_VerifiesBinaryChecksum(t *testing.T) {
	sha := strings.Repeat("a", 64)
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       sha,
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, `BINARY_SHA256='`+sha+`'`) {
		t.Error("script does not embed the expected binary checksum")
	}
	if !strings.Contains(got, "sha256sum -c") {
		t.Error("script does not verify the downloaded binary against the checksum")
	}
	if !strings.Contains(got, `echo "${BINARY_SHA256}  ${STAGE}/agent" | sha256sum -c -`) {
		t.Error("script does not emit the checksum in GNU coreutils format")
	}
	if !strings.Contains(got, "checksum mismatch") {
		t.Error("script does not abort on a checksum mismatch")
	}
}

func TestRenderAgentInstaller_ChecksumGuardRunsBeforeInstall(t *testing.T) {
	for _, command := range []string{"bash", "cmp", "cp", "curl", "install", "ln", "sha256sum"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Fatalf("required test command %q is unavailable: %v", command, err)
		}
	}

	// Every binary the agent package ships, as the script installs it.
	type packaged struct {
		name    string // installed file name in the bin dir
		envName string // test env var prefix for its URL and checksum
		payload string
		url     string
		sha     string
	}
	binaries := []*packaged{
		{name: "phpanel-agent", envName: "BINARY", payload: "trusted agent payload"},
		{name: "phpanel-agent-tool", envName: "TOOL_BINARY", payload: "trusted agent-tool payload"},
		{name: "phpanel-cgexec", envName: "CGEXEC_BINARY", payload: "trusted cgexec payload"},
	}
	sourceDir := t.TempDir()
	for _, b := range binaries {
		source := filepath.Join(sourceDir, "downloaded "+b.name)
		if err := os.WriteFile(source, []byte(b.payload), 0o644); err != nil {
			t.Fatal(err)
		}
		sha, err := service.FileSHA256(source)
		if err != nil {
			t.Fatal(err)
		}
		b.url = (&url.URL{Scheme: "file", Path: source}).String()
		b.sha = sha
	}

	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		NodeType:           "static",
		BinarySHA256:       binaries[0].sha,
		ToolBinarySHA256:   binaries[1].sha,
		CgexecBinarySHA256: binaries[2].sha,
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	start := strings.Index(script, "download_binary() {")
	if start < 0 {
		t.Fatal("rendered script does not contain download_binary")
	}
	endMarker := "\n}\n\nwrite_systemd_unit()"
	end := strings.Index(script[start:], endMarker)
	if end < 0 {
		t.Fatal("rendered script does not contain download_binary")
	}
	downloadFunction := script[start : start+end+2]

	// run executes download_binary against binDir. shas overrides the
	// checksum the script expects for the named binaries.
	run := func(t *testing.T, binDir string, shas map[string]string) ([]byte, error) {
		t.Helper()
		runtimeDir := filepath.Dir(binDir)
		// A 0002 umask makes temp dirs group-writable, which the installer refuses.
		info, err := os.Stat(runtimeDir)
		require.NoError(t, err)
		require.NoError(t, os.Chmod(runtimeDir, info.Mode().Perm()&^0o022))
		function := strings.ReplaceAll(downloadFunction, "/var/lib/phpanel", runtimeDir)
		// macOS has no root group. Ownership is unrelated to this test;
		// keep the generated download and checksum commands unchanged.
		function = strings.ReplaceAll(function, "-o root -g root ", "")
		usrBin := filepath.Join(binDir, "usr-bin")
		if err := os.MkdirAll(usrBin, 0o755); err != nil {
			t.Fatal(err)
		}
		script := "set -euo pipefail\n"
		env := os.Environ()
		for _, b := range binaries {
			sha := b.sha
			if override, ok := shas[b.name]; ok {
				sha = override
			}
			script += b.envName + `_URL="${TEST_` + b.envName + `_URL}"` + "\n"
			script += b.envName + `_SHA256="${TEST_` + b.envName + `_SHA256}"` + "\n"
			env = append(env, "TEST_"+b.envName+"_URL="+b.url, "TEST_"+b.envName+"_SHA256="+sha)
		}
		script += `BIN_PATH="${TEST_BIN_DIR}/phpanel-agent"
TOOL_PATH="${TEST_BIN_DIR}/phpanel-agent-tool"
CGEXEC_PATH="${TEST_BIN_DIR}/phpanel-cgexec"
USR_BIN_DIR="${TEST_USR_BIN_DIR}"
` + function + "\ndownload_binary\n"
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append(env, "TEST_BIN_DIR="+binDir, "TEST_USR_BIN_DIR="+usrBin)
		return cmd.CombinedOutput()
	}

	seedExisting := func(t *testing.T, binDir string) {
		t.Helper()
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, b := range binaries {
			if err := os.WriteFile(filepath.Join(binDir, b.name), []byte("existing "+b.name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertUnchanged := func(t *testing.T, binDir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(binDir, "phpanel-agent.prev")); !os.IsNotExist(err) {
			t.Fatalf("a failed download left a rollback copy behind: %v", err)
		}
		for _, b := range binaries {
			got, err := os.ReadFile(filepath.Join(binDir, b.name))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "existing "+b.name {
				t.Fatalf("existing %s was replaced with %q", b.name, got)
			}
		}
	}

	t.Run("static workers can traverse a private runtime directory after reinstall", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Chmod(root, 0o700))
		state := filepath.Join(root, "agent.state")
		if err := os.WriteFile(state, []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if output, err := run(t, filepath.Join(root, "bin"), nil); err != nil {
				t.Fatalf("download function failed: %v\n%s", err, output)
			}
			for path, want := range map[string]os.FileMode{root: 0o711, state: 0o600} {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Errorf("%s mode = %o, want %o", path, got, want)
				}
			}
		}
	})

	t.Run("static reinstall refuses to expose private files", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Chmod(root, 0o700))
		state := filepath.Join(root, "agent.state")
		require.NoError(t, os.WriteFile(state, []byte("private"), 0o644))
		require.NoError(t, os.Chmod(state, 0o644))
		output, err := run(t, filepath.Join(root, "bin"), nil)
		require.Error(t, err)
		assert.Contains(t, string(output), "check private files")
		info, err := os.Stat(root)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	})

	t.Run("matching checksum installs the binary", func(t *testing.T) {
		binDir := filepath.Join(t.TempDir(), "bin")
		if output, err := run(t, binDir, nil); err != nil {
			t.Fatalf("download function failed: %v\n%s", err, output)
		}
		for _, b := range binaries {
			installed := filepath.Join(binDir, b.name)
			got, err := os.ReadFile(installed)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != b.payload {
				t.Fatalf("installed %s payload = %q, want %q", b.name, got, b.payload)
			}
			// The package links every binary into /usr/bin so operators
			// can run phpanel-agent-tool by name; the script matches it.
			link, err := os.Readlink(filepath.Join(binDir, "usr-bin", b.name))
			if err != nil {
				t.Fatalf("%s is not linked into the usr bin dir: %v", b.name, err)
			}
			if link != installed {
				t.Fatalf("%s link = %q, want %q", b.name, link, installed)
			}
		}
		if _, err := os.Stat(filepath.Join(binDir, "phpanel-agent.prev")); !os.IsNotExist(err) {
			t.Fatalf("a first install has no previous agent to keep: %v", err)
		}
	})

	// The rollback unit restores phpanel-agent.prev when a new agent keeps
	// failing, so replacing an agent must keep the one it replaces.
	t.Run("replacing the agent keeps the previous one for rollback", func(t *testing.T) {
		binDir := filepath.Join(t.TempDir(), "bin")
		seedExisting(t, binDir)
		if output, err := run(t, binDir, nil); err != nil {
			t.Fatalf("download function failed: %v\n%s", err, output)
		}
		prev, err := os.ReadFile(filepath.Join(binDir, "phpanel-agent.prev"))
		if err != nil {
			t.Fatalf("previous agent not kept: %v", err)
		}
		if string(prev) != "existing phpanel-agent" {
			t.Fatalf("phpanel-agent.prev = %q, want the replaced agent", prev)
		}
		if got, _ := os.ReadFile(filepath.Join(binDir, "phpanel-agent")); string(got) != binaries[0].payload {
			t.Fatalf("installed agent = %q, want %q", got, binaries[0].payload)
		}

		// Reinstalling the same agent must not overwrite the rollback copy
		// with the running binary.
		if output, err := run(t, binDir, nil); err != nil {
			t.Fatalf("download function failed: %v\n%s", err, output)
		}
		if prev, _ := os.ReadFile(filepath.Join(binDir, "phpanel-agent.prev")); string(prev) != "existing phpanel-agent" {
			t.Fatalf("reinstall replaced phpanel-agent.prev with %q", prev)
		}
	})

	t.Run("mismatched checksum preserves the installed binary", func(t *testing.T) {
		binDir := filepath.Join(t.TempDir(), "bin")
		seedExisting(t, binDir)
		output, err := run(t, binDir, map[string]string{"phpanel-agent": strings.Repeat("0", 64)})
		if err == nil {
			t.Fatalf("checksum mismatch unexpectedly succeeded:\n%s", output)
		}
		if !strings.Contains(string(output), "checksum mismatch; refusing to install") {
			t.Fatalf("checksum failure output = %q", output)
		}
		assertUnchanged(t, binDir)
	})

	// A bad companion download must not leave a new agent beside an old
	// cgexec or agent-tool: nothing is installed until all three verify.
	for _, name := range []string{"phpanel-agent-tool", "phpanel-cgexec"} {
		t.Run("mismatched "+name+" checksum installs nothing", func(t *testing.T) {
			binDir := filepath.Join(t.TempDir(), "bin")
			seedExisting(t, binDir)
			output, err := run(t, binDir, map[string]string{name: strings.Repeat("0", 64)})
			if err == nil {
				t.Fatalf("checksum mismatch unexpectedly succeeded:\n%s", output)
			}
			if !strings.Contains(string(output), "checksum mismatch; refusing to install") {
				t.Fatalf("checksum failure output = %q", output)
			}
			assertUnchanged(t, binDir)
		})
	}
}

// The closing line names the version of the agent binary just installed,
// read from that binary, never the panel's own build version.
func TestRenderAgentInstaller_ReportsInstalledAgentVersion(t *testing.T) {
	body, err := service.RenderAgentInstaller(baseInstallerInputs())
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	start := strings.Index(script, "report_install() {")
	if start < 0 {
		t.Fatal("rendered script does not contain report_install")
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatal("report_install is not terminated")
	}
	function := script[start : start+end+3]

	run := func(t *testing.T, agent string) string {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "phpanel-agent")
		if err := os.WriteFile(bin, []byte(agent), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", "set -euo pipefail\nBIN_PATH=\"$TEST_BIN\"\nHOSTNAME=node1.example.com\nLISTEN_PORT=9090\n"+function+"report_install\n")
		cmd.Env = append(os.Environ(), "TEST_BIN="+bin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("report_install failed: %v\n%s", err, out)
		}
		return string(out)
	}

	out := run(t, "#!/bin/sh\n[ \"$1\" = version ] || exit 2\necho 'v1.1.0-48-g213e2f8 (commit: 213e2f8, built: 2026-11-15T00:00:00Z)'\n")
	if !strings.Contains(out, "[install] agent installed; version=v1.1.0-48-g213e2f8 (commit: 213e2f8, built: 2026-11-15T00:00:00Z); hostname=node1.example.com\n") {
		t.Fatalf("summary does not report the binary's version:\n%s", out)
	}
	out = run(t, "#!/bin/sh\nexit 1\n")
	if !strings.Contains(out, "version=unknown;") {
		t.Fatalf("an unreadable version is not reported as unknown:\n%s", out)
	}
	if strings.Contains(script, "AGENT_VERSION=") {
		t.Fatal("the script still carries a version the panel supplied")
	}
}

// The installer is apt-only. A non-apt host (AlmaLinux and other
// RHEL-family distros are not supported) must be refused before
// set_hostname, the first step that changes the host.
func TestRenderAgentInstaller_RefusesNonAptHostBeforeChangingIt(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("required test command bash is unavailable: %v", err)
	}
	body, err := service.RenderAgentInstaller(baseInstallerInputs())
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)

	steps := script[strings.LastIndex(script, "\nrequire_root\n")+1:]
	last := -1
	for _, step := range []string{"require_root\n", "require_apt\n", "set_hostname\n", "ensure_packages\n"} {
		i := strings.Index(steps, step)
		if i <= last {
			t.Fatalf("step %q missing or out of order in:\n%s", step, steps)
		}
		last = i
	}

	start := strings.Index(script, "require_apt() {")
	if start < 0 {
		t.Fatal("rendered script does not define require_apt")
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatal("require_apt is not terminated")
	}
	guard := "set -euo pipefail\n" + script[start:start+end+3] + "require_apt\n"
	run := func(pathDir string) ([]byte, error) {
		cmd := exec.Command("bash", "-c", guard)
		cmd.Env = []string{"PATH=" + pathDir}
		return cmd.CombinedOutput()
	}

	output, err := run(t.TempDir())
	if err == nil {
		t.Fatalf("guard accepted a host without apt-get:\n%s", output)
	}
	if !strings.Contains(string(output), "Debian-family hosts only") {
		t.Fatalf("guard output = %q, want the supported-distro message", output)
	}

	withApt := t.TempDir()
	if err := os.WriteFile(filepath.Join(withApt, "apt-get"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := run(withApt); err != nil {
		t.Fatalf("guard refused a host with apt-get: %v\n%s", err, output)
	}
}

func TestRenderAgentInstaller_RejectsMissingOrBadChecksum(t *testing.T) {
	for _, sha := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		_, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
			PanelURL:           "https://panel.example.com",
			BootstrapToken:     testToken,
			CAFingerprint:      testFingerprint,
			BinarySHA256:       sha,
			ToolBinarySHA256:   toolSHA,
			CgexecBinarySHA256: cgexecSHA,
		})
		if err == nil || !strings.Contains(err.Error(), "binary_sha256") {
			t.Errorf("sha %q: err=%v, want a binary_sha256 error", sha, err)
		}
	}
}

// The agent package ships phpanel-agent-tool and phpanel-cgexec beside the
// agent, and tenant cron runs through cgexec. The script must refuse to
// render unless it can verify both.
func TestRenderAgentInstaller_RejectsMissingOrBadCompanionChecksums(t *testing.T) {
	for _, tc := range []struct {
		field  string
		tool   string
		cgexec string
	}{
		{field: "tool_binary_sha256", tool: "", cgexec: cgexecSHA},
		{field: "tool_binary_sha256", tool: strings.Repeat("A", 64), cgexec: cgexecSHA},
		{field: "cgexec_binary_sha256", tool: toolSHA, cgexec: ""},
		{field: "cgexec_binary_sha256", tool: toolSHA, cgexec: strings.Repeat("a", 63)},
	} {
		_, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
			PanelURL:           "https://panel.example.com",
			BootstrapToken:     testToken,
			CAFingerprint:      testFingerprint,
			BinarySHA256:       strings.Repeat("a", 64),
			ToolBinarySHA256:   tc.tool,
			CgexecBinarySHA256: tc.cgexec,
		})
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("tool %q cgexec %q: err=%v, want a %s error", tc.tool, tc.cgexec, err, tc.field)
		}
	}
}

func TestRenderAgentInstaller_DownloadsEveryPackagedBinary(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com/",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	for _, want := range []string{
		`BINARY_URL='https://panel.example.com/api/downloads/agent/linux-amd64'`,
		`TOOL_BINARY_URL='https://panel.example.com/api/downloads/agent-tool/linux-amd64'`,
		`CGEXEC_BINARY_URL='https://panel.example.com/api/downloads/cgexec/linux-amd64'`,
		`TOOL_BINARY_SHA256='` + toolSHA + `'`,
		`CGEXEC_BINARY_SHA256='` + cgexecSHA + `'`,
		// The agent writes cron lines that call phpanel-cgexec in the
		// directory of its own executable, so it must land beside it.
		`BIN_PATH="/var/lib/phpanel/bin/phpanel-agent"`,
		`TOOL_PATH="/var/lib/phpanel/bin/phpanel-agent-tool"`,
		`CGEXEC_PATH="/var/lib/phpanel/bin/phpanel-cgexec"`,
		`USR_BIN_DIR="/usr/bin"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered script missing %q", want)
		}
	}
}

func TestRenderAgentInstaller_ExplicitCompanionBinaryURLs(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinaryURL:      "https://cdn.example.com/agent-tool",
		ToolBinarySHA256:   toolSHA,
		CgexecBinaryURL:    "https://cdn.example.com/cgexec",
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	for _, want := range []string{
		`TOOL_BINARY_URL='https://cdn.example.com/agent-tool'`,
		`CGEXEC_BINARY_URL='https://cdn.example.com/cgexec'`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered script missing %q", want)
		}
	}
}

func TestFileSHA256(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := service.FileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	const want = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got != want {
		t.Errorf("FileSHA256 = %s, want %s", got, want)
	}
	if _, err := service.FileSHA256(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("FileSHA256 on a missing file must error")
	}
}

func TestRenderAgentInstaller_RequiredFields(t *testing.T) {
	cases := []struct {
		name string
		in   service.AgentInstallerInputs
		want string // substring of the err
	}{
		{
			name: "missing panel url",
			in: service.AgentInstallerInputs{
				BootstrapToken: testToken, CAFingerprint: testFingerprint,
			},
			want: "panel_url",
		},
		{
			name: "missing token",
			in: service.AgentInstallerInputs{
				PanelURL: "https://example.com", CAFingerprint: testFingerprint,
			},
			want: "bootstrap_token",
		},
		{
			name: "missing fingerprint",
			in: service.AgentInstallerInputs{
				PanelURL: "https://example.com", BootstrapToken: testToken,
			},
			want: "ca_fingerprint",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.RenderAgentInstaller(tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestRenderAgentInstaller_HappyPath(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com/",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
		Hostname:           "node1.example.com",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	got := string(body)

	wants := []string{
		"#!/usr/bin/env bash",
		"set -euo pipefail",
		"https://panel.example.com",
		testToken,
		testFingerprint,
		"node1.example.com",
		"/api/downloads/agent/linux-amd64",
		"hostnamectl set-hostname",
		// idempotent script — no longer refuses to overwrite
		"systemctl restart phpanel-agent.service",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("rendered script missing %q", w)
		}
	}
	// Strict: the prior cut-corner refused to overwrite agent.yaml.
	// Make sure the new idempotent flow doesn't regress.
	if strings.Contains(got, "refusing to overwrite") {
		t.Error("rendered script still has refuse-to-overwrite branch; idempotency regression")
	}
}

// The installer provisions the full mail stack (postfix + dovecot), so
// it must also enable rspamd — otherwise the panel's per-tenant spam
// settings are pushed to a node that has no spam scanner installed and
// silently do nothing (rspamd + its redis backend are never provisioned
// and postfix gets no rspamd milter).
func TestRenderAgentInstaller_EnablesRspamdSpamFiltering(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, `spam: "rspamd"`) {
		t.Errorf("agent.yaml must enable rspamd spam filtering")
	}
	if strings.Contains(got, `spam: ""`) {
		t.Error("agent.yaml still ships with spam scanning disabled")
	}
}

func TestRenderAgentInstaller_DefaultPort(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
		// ListenPort intentionally zero → default 9090 applied.
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "LISTEN_PORT='9090'") {
		t.Errorf("expected default LISTEN_PORT=9090 in script")
	}
}

func TestRenderAgentInstaller_ExplicitBinaryURL(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
		BinaryURL:          "https://cdn.example.com/agent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "BINARY_URL='https://cdn.example.com/agent'") {
		t.Errorf("explicit BinaryURL not honored")
	}
}

func TestRenderAgentInstaller_PanelGRPCAddrEmitsControlSection(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		PanelGRPCAddr:      "panel.example.com:9090",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := writtenAgentYAML(t, string(body), "node1.example.com")
	for _, w := range []string{
		`control:`,
		`enabled: true`,
		`panel_endpoint: "panel.example.com:9090"`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("agent.yaml missing %q\nfull:\n%s", w, got)
		}
	}
}

func TestRenderAgentInstaller_NoPanelGRPCAddrSkipsControlSection(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if strings.Contains(got, "panel_endpoint:") {
		t.Errorf("rendered script unexpectedly contains panel_endpoint when PanelGRPCAddr empty")
	}
}

func TestRenderAgentInstaller_CSMConfig(t *testing.T) {
	body, err := service.RenderAgentInstaller(service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
		CSM: &service.AgentInstallerCSMConfig{
			PanelBaseURL: "https://panel.example.com",
			AlertEmail:   "ops@example.com",
			AlertFrom:    "csm@example.com",
			AutoResponse: false,
			WebhookURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/findings",
			VerdictURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/verdict",
			WebhookHMAC:  csmWebhookHMAC,
			VerdictHMAC:  csmVerdictHMAC,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := writtenAgentYAML(t, string(body), "node1.example.com")
	wants := []string{
		`security:`,
		`csm: "csm"`,
		`panel_base_url: "https://panel.example.com"`,
		`alert_email: "ops@example.com"`,
		`alert_from: "csm@example.com"`,
		`auto_response: false`,
		`webhook_url: "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/findings"`,
		`verdict_url: "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/verdict"`,
		`webhook_hmac: "` + csmWebhookHMAC + `"`,
		`verdict_hmac: "` + csmVerdictHMAC + `"`,
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("agent.yaml missing %q\nfull:\n%s", w, got)
		}
	}
	// The panel serves no threat-intel lookup and the agent owns the CSM
	// web UI token, so neither reaches the node from the panel.
	for _, key := range []string{"upstream_url:", "upstream_token:", "webui_token:"} {
		if strings.Contains(got, key) {
			t.Errorf("agent.yaml carries %q\nfull:\n%s", key, got)
		}
	}
}

// The panel's auto-response default reaches agent.yaml as a YAML boolean.
func TestRenderAgentInstaller_CSMAutoResponseOn(t *testing.T) {
	in := baseInstallerInputs()
	in.CSM = hostileCSMConfig()
	in.CSM.AutoResponse = true
	body, err := service.RenderAgentInstaller(in)
	if err != nil {
		t.Fatal(err)
	}
	got := writtenAgentYAML(t, string(body), "node1.example.com")
	if !strings.Contains(got, "auto_response: true") {
		t.Errorf("agent.yaml lacks auto_response: true\n%s", got)
	}
}

// csm_config.infra_ips carries PHPANEL_CSM_INFRA_IPS, the admin addresses
// the agent needs before it lets CSM block: CSM blocks SSH logins from every
// other address.
func TestRenderAgentInstaller_CSMInfraIPs(t *testing.T) {
	for name, entries := range map[string][]string{
		"none":    nil,
		"one":     {"203.0.113.7"},
		"several": {"203.0.113.7", "198.51.100.0/24", "2001:db8::7", "2001:db8:1::/48"},
	} {
		t.Run(name, func(t *testing.T) {
			in := baseInstallerInputs()
			in.CSM = hostileCSMConfig()
			in.CSM.AutoResponse = true
			in.CSM.InfraIPs = entries
			got := installAgentConfig(t, in, "node1.example.com").Provisioners.Security.CSMConfig
			if !got.AutoResponse {
				t.Error("agent.yaml lost auto_response")
			}
			if !slices.Equal(got.InfraIPs, entries) {
				t.Errorf("infra_ips = %q, want %q", got.InfraIPs, entries)
			}
		})
	}
}

// The agent compares infra prefixes with the panel's unmapped address.
// A mapped /128 must not count as a separate operator address and enable
// blocking when only the panel was exempted.
func TestRenderAgentInstaller_CSMInfraIPsNormalizesMappedIPv4(t *testing.T) {
	in := baseInstallerInputs()
	in.PanelURL = "https://192.0.2.10"
	in.PanelGRPCAddr = "198.51.100.20:9090"
	in.CSM = hostileCSMConfig()
	in.CSM.PanelBaseURL = in.PanelURL
	in.CSM.AutoResponse = true
	in.CSM.InfraIPs = []string{
		"::ffff:192.0.2.10/128", "::ffff:c633:6414/128", "::ffff:203.0.113.7", "::ffff:203.0.113.7/120",
		"::ffff:203.0.113.7/127", "::ffff:128.0.0.0/97",
	}
	original := slices.Clone(in.CSM.InfraIPs)
	got := installAgentConfig(t, in, "node1.example.com").Provisioners.Security.CSMConfig
	assert.Equal(t, []string{
		"192.0.2.10/32", "198.51.100.20/32", "203.0.113.7", "203.0.113.0/24", "203.0.113.6/31", "128.0.0.0/1",
	}, got.InfraIPs)
	assert.Equal(t, original, in.CSM.InfraIPs, "rendering must not change the shared panel config")
}

func TestRenderAgentInstaller_RejectsUnsafeMappedInfraIPs(t *testing.T) {
	for _, entry := range []string{"::ffff:0.0.0.0/96", "::ffff:203.0.113.7/96", "::ffff:0:0/96", "::ffff:203.0.113.7/95"} {
		t.Run(entry, func(t *testing.T) {
			in := baseInstallerInputs()
			in.CSM = hostileCSMConfig()
			in.CSM.InfraIPs = []string{entry}
			body, err := service.RenderAgentInstaller(in)
			require.ErrorContains(t, err, "csm infra_ips")
			assert.Empty(t, body)
		})
	}
}

// installedAgentConfig mirrors the agent's config struct (koanf keys in
// phpanel-server-agent internal/config) for the keys these tests read.
type installedAgentConfig struct {
	Bootstrap struct {
		Token             string `yaml:"token"`
		CoreCAFingerprint string `yaml:"core_ca_fingerprint"`
	} `yaml:"bootstrap"`
	Control struct {
		Enabled       bool   `yaml:"enabled"`
		PanelEndpoint string `yaml:"panel_endpoint"`
	} `yaml:"control"`
	Provisioners struct {
		Security struct {
			CSM       string `yaml:"csm"`
			CSMConfig struct {
				AutoResponse bool     `yaml:"auto_response"`
				InfraIPs     []string `yaml:"infra_ips"`
			} `yaml:"csm_config"`
		} `yaml:"security"`
	} `yaml:"provisioners"`
	DAV struct {
		Enabled bool `yaml:"enabled"`
		Draft   struct {
			Enabled           bool   `yaml:"enabled"`
			IMAPTLSServerName string `yaml:"imap_tls_server_name"`
		} `yaml:"draft"`
	} `yaml:"dav"`
	Runtimes struct {
		RequireNsjail bool `yaml:"require_nsjail"`
	} `yaml:"runtimes"`
	SSL struct {
		ACME struct {
			Email string `yaml:"email"`
		} `yaml:"acme"`
	} `yaml:"ssl"`
}

// installAgentConfig renders the script for in and parses the agent.yaml
// its write_config step writes, as the agent reads it.
func installAgentConfig(t *testing.T, in service.AgentInstallerInputs, hostname string) installedAgentConfig {
	t.Helper()
	body, err := service.RenderAgentInstaller(in)
	if err != nil {
		t.Fatal(err)
	}
	raw := writtenAgentYAML(t, string(body), hostname)
	var cfg installedAgentConfig
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("agent.yaml does not parse: %v\n%s", err, raw)
	}
	return cfg
}

// writtenAgentYAML runs the rendered script's variables and its
// write_config step on a host whose kernel hostname is hostname, and
// returns the agent.yaml it writes, after shell expansion.
func writtenAgentYAML(t *testing.T, script, hostname string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if output, err := runWriteAgentConfig(t, script, hostname, path); err != nil {
		t.Fatalf("write_config failed: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func runWriteAgentConfig(t *testing.T, script, hostname, path string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("required test command bash is unavailable: %v", err)
	}
	headerStart := strings.Index(script, "set -euo pipefail\n")
	headerEnd := strings.Index(script, "\nrequire_root() {")
	start := strings.Index(script, "write_config() {")
	if headerStart < 0 || headerEnd < 0 || start < 0 {
		t.Fatal("rendered script does not contain its variables and write_config")
	}
	end := strings.Index(script[start:], "\n}\n\ndownload_binary()")
	if end < 0 {
		t.Fatal("rendered script does not contain write_config")
	}
	header := script[headerStart:headerEnd]
	// The test is not root; the directory step is unrelated to the content.
	function := strings.Replace(script[start:start+end+2], "install -d -m 0700 -o root -g root /etc/phpanel", "true", 1)

	cmd := exec.Command("bash", "-c", header+`
CONFIG_PATH="${TEST_CONFIG_PATH}"
hostname() { printf '%s\n' "${TEST_KERNEL_HOSTNAME}"; }
`+function+"\nwrite_config\n")
	cmd.Env = append(os.Environ(), "TEST_CONFIG_PATH="+path, "TEST_KERNEL_HOSTNAME="+hostname)
	return cmd.CombinedOutput()
}

func baseInstallerInputs() service.AgentInstallerInputs {
	return service.AgentInstallerInputs{
		PanelURL:           "https://panel.example.com",
		BootstrapToken:     testToken,
		CAFingerprint:      testFingerprint,
		Hostname:           "node1.example.com",
		BinarySHA256:       strings.Repeat("a", 64),
		ToolBinarySHA256:   toolSHA,
		CgexecBinarySHA256: cgexecSHA,
	}
}

// Webmail keeps calendars, contacts, drafts, and attachments on the agent
// DAV listener, which the agent leaves off unless agent.yaml enables it.
// The draft route needs the TLS name Dovecot's host certificate carries:
// the host's own name, which the agent also issues that certificate for.
func TestRenderAgentInstaller_AgentConfigEnablesWebmailDAV(t *testing.T) {
	cfg := installAgentConfig(t, baseInstallerInputs(), "node1.example.com")
	if cfg.Bootstrap.Token != testToken || cfg.Bootstrap.CoreCAFingerprint != testFingerprint {
		t.Errorf("bootstrap = %+v", cfg.Bootstrap)
	}
	if !cfg.DAV.Enabled {
		t.Error("dav.enabled must be true")
	}
	if !cfg.DAV.Draft.Enabled {
		t.Error("dav.draft.enabled must be true")
	}
	if cfg.DAV.Draft.IMAPTLSServerName != "node1.example.com" {
		t.Errorf("dav.draft.imap_tls_server_name = %q, want the host name", cfg.DAV.Draft.IMAPTLSServerName)
	}

	// A node registered without a hostname keeps the name the host has.
	in := baseInstallerInputs()
	in.Hostname = ""
	cfg = installAgentConfig(t, in, "srv7.example.com")
	if cfg.DAV.Draft.IMAPTLSServerName != "srv7.example.com" {
		t.Errorf("dav.draft.imap_tls_server_name = %q, want the kernel hostname", cfg.DAV.Draft.IMAPTLSServerName)
	}
}

// The agent's host bootstrap installs nsjail on every supported distro, so
// a node that ends up without it must refuse to run tenants unjailed.
func TestRenderAgentInstaller_AgentConfigRequiresNsjail(t *testing.T) {
	cfg := installAgentConfig(t, baseInstallerInputs(), "node1.example.com")
	if !cfg.Runtimes.RequireNsjail {
		t.Error("runtimes.require_nsjail must be true")
	}
}

// The agent builds its ACME client only at start. The fleet email pushed
// after bootstrap does not start it, so agent.yaml must carry the email the
// panel already has, in every branch of the template.
func TestRenderAgentInstaller_AgentConfigCarriesFleetACMEEmail(t *testing.T) {
	in := baseInstallerInputs()
	in.ACMEEmail = "ops+acme@example.com"
	in.PanelGRPCAddr = "panel.example.com:9090"
	in.CSM = &service.AgentInstallerCSMConfig{
		PanelBaseURL: "https://panel.example.com",
		WebhookURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/findings",
		VerdictURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/verdict",
		WebhookHMAC:  csmWebhookHMAC,
		VerdictHMAC:  csmVerdictHMAC,
	}
	cfg := installAgentConfig(t, in, "node1.example.com")
	if cfg.SSL.ACME.Email != "ops+acme@example.com" {
		t.Errorf("ssl.acme.email = %q", cfg.SSL.ACME.Email)
	}
	if !cfg.Control.Enabled || cfg.Control.PanelEndpoint != "panel.example.com:9090" {
		t.Errorf("control = %+v", cfg.Control)
	}
	if cfg.Provisioners.Security.CSM != "csm" {
		t.Errorf("provisioners.security.csm = %q", cfg.Provisioners.Security.CSM)
	}
	if !cfg.DAV.Enabled || !cfg.Runtimes.RequireNsjail {
		t.Errorf("dav = %+v, runtimes = %+v", cfg.DAV, cfg.Runtimes)
	}

	cfg = installAgentConfig(t, baseInstallerInputs(), "node1.example.com")
	if cfg.SSL.ACME.Email != "" {
		t.Errorf("ssl.acme.email = %q without a fleet email, want empty", cfg.SSL.ACME.Email)
	}
}

// The email lands in a root shell heredoc and in YAML, so only plain
// addresses render.
func TestRenderAgentInstaller_RejectsUnsafeACMEEmail(t *testing.T) {
	for _, email := range []string{
		"$(reboot)@example.com",
		"`id`@example.com",
		`ops"@example.com`,
		"ops@example.com\nssl: {}",
		"ops@localhost",
		"not-an-address",
	} {
		in := baseInstallerInputs()
		in.ACMEEmail = email
		if _, err := service.RenderAgentInstaller(in); err == nil || !strings.Contains(err.Error(), "acme_email") {
			t.Errorf("email %q: err=%v, want an acme_email error", email, err)
		}
	}
}

// Read the unit from the same agent checkout as the compiled protocol.
// A workspace can pair two feature branches beside a main checkout.
func agentPackagedUnit(t *testing.T, name string) string {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/pidginhost/ph-panel-agent").Output()
	require.NoError(t, err)
	require.NotEmpty(t, strings.TrimSpace(string(dir)))
	path := filepath.Join(strings.TrimSpace(string(dir)), "deployments", "systemd", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the agent's packaged %s: %v", name, err)
	}
	return string(data)
}

// heredoc returns the body of the heredoc that follows opener in script.
func heredoc(t *testing.T, script, opener, terminator string) string {
	t.Helper()
	start := strings.Index(script, opener)
	if start < 0 {
		t.Fatalf("rendered script has no %q", opener)
	}
	start += len(opener)
	end := strings.Index(script[start:], "\n"+terminator+"\n")
	if end < 0 {
		t.Fatalf("heredoc after %q is not terminated by %q", opener, terminator)
	}
	return script[start : start+end+1]
}

// A node installed by this script must roll back a failed agent update the
// same way a packaged node does: the same rollback unit, wired through
// OnFailure= under the same restart policy. The rollback command's one-shot
// behaviour is exercised separately with real files.
func TestRenderAgentInstaller_SystemdUnitMatchesPackagedRollback(t *testing.T) {
	body, err := service.RenderAgentInstaller(baseInstallerInputs())
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)

	unit := heredoc(t, script, "cat > /etc/systemd/system/phpanel-agent.service <<UNIT\n", "UNIT")
	lines := strings.Split(unit, "\n")
	checked := 0
	for _, line := range strings.Split(agentPackagedUnit(t, "phpanel-agent.service"), "\n") {
		key, _, _ := strings.Cut(line, "=")
		switch key {
		case "OnFailure", "StartLimitBurst", "StartLimitIntervalSec", "Restart", "RestartSec":
			checked++
			found := false
			for _, got := range lines {
				found = found || got == line
			}
			if !found {
				t.Errorf("agent unit is missing %q from the packaged unit\n%s", line, unit)
			}
		}
	}
	if checked != 5 {
		t.Fatalf("packaged unit carried %d of the 5 rollback and restart directives; update this test with it", checked)
	}

	rollback := heredoc(t, script, "cat > /etc/systemd/system/phpanel-agent-rollback.service <<'UNIT'\n", "UNIT")
	if want := agentPackagedUnit(t, "phpanel-agent-rollback.service"); rollback != want {
		t.Errorf("rollback unit differs from the agent package's\ngot:\n%s\nwant:\n%s", rollback, want)
	}
}

func hostileCSMConfig() *service.AgentInstallerCSMConfig {
	return &service.AgentInstallerCSMConfig{
		PanelBaseURL: "https://panel.example.com",
		WebhookURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/findings",
		VerdictURL:   "https://panel.example.com/api/csm/agents/11111111-1111-1111-1111-111111111111/verdict",
		WebhookHMAC:  csmWebhookHMAC,
		VerdictHMAC:  csmVerdictHMAC,
	}
}

// The script runs as root and every value reaches it from operator input
// or the database. A value that is not in its field's grammar must be
// refused, never rendered.
func TestRenderAgentInstaller_RejectsHostileValues(t *testing.T) {
	const payload = "$(echo pwned)"
	cases := []struct {
		field string
		edit  func(*service.AgentInstallerInputs)
	}{
		{"hostname", func(in *service.AgentInstallerInputs) { in.Hostname = "node1" + payload }},
		{"hostname", func(in *service.AgentInstallerInputs) { in.Hostname = "node1`id`.example.com" }},
		{"hostname", func(in *service.AgentInstallerInputs) { in.Hostname = "node1.example.com\nreboot" }},
		{"hostname", func(in *service.AgentInstallerInputs) { in.Hostname = "-node.example.com" }},
		{"panel_url", func(in *service.AgentInstallerInputs) { in.PanelURL = "https://panel.example.com/" + payload }},
		{"panel_url", func(in *service.AgentInstallerInputs) { in.PanelURL = "https://panel.example.com/'x" }},
		{"panel_url", func(in *service.AgentInstallerInputs) { in.PanelURL = "javascript:alert(1)" }},
		{"binary_url", func(in *service.AgentInstallerInputs) { in.BinaryURL = "https://cdn.example.com/`id`" }},
		{"tool_binary_url", func(in *service.AgentInstallerInputs) { in.ToolBinaryURL = "https://cdn.example.com/\"x" }},
		{"cgexec_binary_url", func(in *service.AgentInstallerInputs) { in.CgexecBinaryURL = "https://u:p@cdn.example.com/c" }},
		{"panel_grpc_addr", func(in *service.AgentInstallerInputs) { in.PanelGRPCAddr = "panel.example.com:9090" + payload }},
		{"panel_grpc_addr", func(in *service.AgentInstallerInputs) { in.PanelGRPCAddr = "panel.example.com" }},
		{"bootstrap_token", func(in *service.AgentInstallerInputs) { in.BootstrapToken = "x'" + payload + "'" }},
		{"ca_fingerprint", func(in *service.AgentInstallerInputs) { in.CAFingerprint = "sha256:" + payload }},
		{"listen_port", func(in *service.AgentInstallerInputs) { in.ListenPort = 70000 }},
		{"csm panel_base_url", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.PanelBaseURL = "https://panel.example.com/" + payload
		}},
		{"csm webhook_url", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.WebhookURL = "https://panel.example.com/`id`"
		}},
		{"csm alert_email", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.AlertEmail = "`id`@example.com"
		}},
		{"csm alert_from", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.AlertFrom = "csm@example.com\" bad"
		}},
		{"csm webhook_hmac", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.WebhookHMAC = "x'" + payload
		}},
		{"csm verdict_hmac", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.VerdictHMAC = "not hex"
		}},
		{"csm infra_ips", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.InfraIPs = []string{"203.0.113.7", `203.0.113.8", "0.0.0.0/0`}
		}},
		{"csm infra_ips", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.InfraIPs = []string{"203.0.113.7" + payload}
		}},
		{"csm infra_ips", func(in *service.AgentInstallerInputs) {
			in.CSM = hostileCSMConfig()
			in.CSM.InfraIPs = []string{"::/0"}
		}},
	}
	for _, tc := range cases {
		in := baseInstallerInputs()
		tc.edit(&in)
		body, err := service.RenderAgentInstaller(in)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: err=%v, want a %s error; rendered:\n%s", tc.field, err, tc.field, body)
		}
	}
}

// Every template branch renders a script bash accepts.
func TestRenderAgentInstaller_ScriptParses(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("required test command bash is unavailable: %v", err)
	}
	full := baseInstallerInputs()
	full.PanelGRPCAddr = "panel.example.com:9090"
	full.ACMEEmail = "ops@example.com"
	full.CSM = hostileCSMConfig()
	full.CSM.AlertEmail = "ops@example.com"
	full.CSM.InfraIPs = []string{"203.0.113.7", "2001:db8::/48"}
	bare := baseInstallerInputs()
	bare.Hostname = ""
	for name, in := range map[string]service.AgentInstallerInputs{"full": full, "bare": bare} {
		body, err := service.RenderAgentInstaller(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(string(body))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: bash -n: %v\n%s", name, err, output)
		}
	}
}

// goldenInstallerInputs sets every optional section (control, CSM, ACME) so
// the golden covers all template branches.
func goldenInstallerInputs() service.AgentInstallerInputs {
	in := baseInstallerInputs()
	in.PanelGRPCAddr = "panel.example.com:9090"
	in.ACMEEmail = "ops@example.com"
	in.CSM = hostileCSMConfig()
	in.CSM.AlertEmail = "ops@example.com"
	in.CSM.AlertFrom = "csm@example.com"
	in.CSM.InfraIPs = []string{"203.0.113.7", "2001:db8::/48"}
	return in
}

// A hosting node, named or defaulted, gets exactly the script it always got.
func TestRenderAgentInstaller_HostingMatchesGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/agent_installer_hosting.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, nodeType := range []string{"", "hosting"} {
		in := goldenInstallerInputs()
		in.NodeType = nodeType
		body, err := service.RenderAgentInstaller(in)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != string(want) {
			t.Errorf("node type %q: script differs from testdata/agent_installer_hosting.golden", nodeType)
		}
	}
}

const dnsOnlyProvisioners = `  # DNS only. The agent turns web and mail on when their keys are absent.
  system: "none"
  web: ""
  dns: "knot"
  mail: { smtp: "", imap: "", spam: "" }
`

// A dns_only node runs only Knot and CSM plus the shared agent services: no
// Linux accounts, web, databases, mail, runtimes, webmail DAV or ACME.
func TestRenderAgentInstaller_DNSOnlyNode(t *testing.T) {
	in := goldenInstallerInputs()
	in.NodeType = "dns_only"
	body, err := service.RenderAgentInstaller(in)
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	if !strings.Contains(script, dnsOnlyProvisioners) {
		t.Fatalf("script lacks the DNS-only provisioners block:\n%s", script)
	}
	hostingBody, err := service.RenderAgentInstaller(goldenInstallerInputs())
	if err != nil {
		t.Fatal(err)
	}

	parse := func(script string) map[string]any {
		raw := writtenAgentYAML(t, script, "node1.example.com")
		var cfg map[string]any
		if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatalf("agent.yaml does not parse: %v\n%s", err, raw)
		}
		return cfg
	}
	cfg, hosting := parse(script), parse(string(hostingBody))

	for _, key := range []string{"tenants", "runtimes", "dav", "ssl"} {
		if _, ok := hosting[key]; !ok {
			t.Fatalf("hosting agent.yaml lacks %s; the comparison below is void", key)
		}
		if v, ok := cfg[key]; ok {
			t.Errorf("%s = %v, want the section absent on a DNS-only node", key, v)
		}
	}
	// mTLS bootstrap, control channel, state and observability match hosting.
	for _, key := range []string{"bootstrap", "certs_dir", "server", "state", "observability", "control"} {
		if !reflect.DeepEqual(cfg[key], hosting[key]) {
			t.Errorf("%s = %v, want hosting's %v", key, cfg[key], hosting[key])
		}
	}
	if len(cfg) != 7 {
		t.Errorf("agent.yaml sections = %v, want the six shared ones and provisioners", cfg)
	}

	p, _ := cfg["provisioners"].(map[string]any)
	if p["system"] != "none" || p["dns"] != "knot" {
		t.Errorf("system = %v, dns = %v", p["system"], p["dns"])
	}
	// web and mail must be present and empty: an absent key means the
	// agent default (nginx, postfix, dovecot, rspamd).
	if v, ok := p["web"]; !ok || v != "" {
		t.Errorf("web = %v (present %v), want explicit empty", v, ok)
	}
	if _, ok := p["db"]; ok {
		t.Errorf("db = %v, want absent", p["db"])
	}
	mail, _ := p["mail"].(map[string]any)
	for _, key := range []string{"smtp", "imap", "spam"} {
		if v, ok := mail[key]; !ok || v != "" {
			t.Errorf("mail.%s = %v (present %v), want explicit empty", key, v, ok)
		}
	}
	hostingProv, _ := hosting["provisioners"].(map[string]any)
	if p["security"] == nil || !reflect.DeepEqual(p["security"], hostingProv["security"]) {
		t.Errorf("security = %v, want hosting's CSM block %v", p["security"], hostingProv["security"])
	}
}

func TestRenderAgentInstaller_RejectsUnknownNodeType(t *testing.T) {
	in := baseInstallerInputs()
	in.NodeType = "dns-only"
	if _, err := service.RenderAgentInstaller(in); err == nil || !strings.Contains(err.Error(), "node_type") {
		t.Fatalf("err = %v, want a node_type error", err)
	}
}

func TestRenderAgentInstaller_StaticProfile(t *testing.T) {
	in := goldenInstallerInputs()
	in.NodeType = "static"
	body, err := service.RenderAgentInstaller(in)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(writtenAgentYAML(t, string(body), "node1.example.com")), &got))
	assert.Equal(t, "static", got["profile"])
	assert.Equal(t, map[string]any{"home_base": "/home"}, got["tenants"])
	assert.NotContains(t, got, "runtimes")
	assert.NotContains(t, got, "dav")
	p := got["provisioners"].(map[string]any)
	assert.Equal(t, "nginx", p["web"])
	assert.Contains(t, p, "security")
	assert.Len(t, p, 2)
	assert.Contains(t, got, "control")
	assert.Equal(t, in.ACMEEmail, got["ssl"].(map[string]any)["acme"].(map[string]any)["email"])
	in.DNS = true
	p = installerProvisioners(t, in)
	assert.Equal(t, "knot", p["dns"])
	assert.Equal(t, "nginx", p["web"])
	assert.Contains(t, p, "security")
	assert.Len(t, p, 3)
}

func installerProvisioners(t *testing.T, in service.AgentInstallerInputs) map[string]any {
	t.Helper()
	body, err := service.RenderAgentInstaller(in)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(writtenAgentYAML(t, string(body), "node1.example.com")), &got))
	return got["provisioners"].(map[string]any)
}
