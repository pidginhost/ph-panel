package service_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestRenderAgentInstaller_ValidatesIPv6Zones(t *testing.T) {
	for _, zone := range []string{"eth0", "2", "enp1s0.100"} {
		in := baseInstallerInputs()
		in.PanelGRPCAddr = "[2001:db8::1%" + zone + "]:9090"
		cfg := installAgentConfig(t, in, in.Hostname)
		assert.Equal(t, in.PanelGRPCAddr, cfg.Control.PanelEndpoint)
	}
	for _, zone := range []string{"eth0\"", "eth0\\n", "eth0\nssl: {}", "eth 0", "$(id)", "eth0%other"} {
		t.Run(zone, func(t *testing.T) {
			in := baseInstallerInputs()
			in.PanelGRPCAddr = "[2001:db8::1%" + zone + "]:9090"
			body, err := service.RenderAgentInstaller(in)
			require.ErrorContains(t, err, "panel_grpc_addr")
			assert.Empty(t, body)
		})
	}
}

func TestRenderAgentInstaller_RejectsUnsafeKernelHostnameBeforeWriting(t *testing.T) {
	in := baseInstallerInputs()
	in.Hostname = ""
	body, err := service.RenderAgentInstaller(in)
	require.NoError(t, err)
	for _, hostname := range []string{"", "node\".example.com", "node\\name", "node\nssl: {}", "-node.example.com", "node..example.com"} {
		t.Run(hostname, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.yaml")
			require.NoError(t, os.WriteFile(path, []byte("original config"), 0o600))
			output, err := runWriteAgentConfig(t, string(body), hostname, path)
			require.Error(t, err, "%s", output)
			assert.Contains(t, string(output), "invalid host name")
			config, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, "original config", string(config))
		})
	}
}

// A short name passes the syntax check but gives the node no host
// certificate and no webmail drafts, so the installer stops before writing.
func TestRenderAgentInstaller_RejectsShortKernelHostname(t *testing.T) {
	in := baseInstallerInputs()
	in.Hostname = ""
	body, err := service.RenderAgentInstaller(in)
	require.NoError(t, err)
	for _, hostname := range []string{"node1", "localhost"} {
		t.Run(hostname, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.yaml")
			require.NoError(t, os.WriteFile(path, []byte("original config"), 0o600))
			output, err := runWriteAgentConfig(t, string(body), hostname, path)
			require.Error(t, err, "%s", output)
			assert.Contains(t, string(output), "not fully qualified")
			config, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, "original config", string(config))
		})
	}
}

// Run the exact shell command systemd executes, with paths redirected into
// a private directory and service operations recorded instead of executed.
func installerRollbackCommand(t *testing.T, binDir string) string {
	t.Helper()
	body, err := service.RenderAgentInstaller(baseInstallerInputs())
	require.NoError(t, err)
	unit := heredoc(t, string(body), "cat > /etc/systemd/system/phpanel-agent-rollback.service <<'UNIT'\n", "UNIT")
	unit = strings.ReplaceAll(unit, "\\\n", " ")
	_, command, ok := strings.Cut(unit, "ExecStart=/bin/sh -c '")
	require.True(t, ok, "rollback unit must execute a shell command")
	command, ok = strings.CutSuffix(strings.TrimSpace(command), "'")
	require.True(t, ok, "rollback command must close its quote")
	return strings.ReplaceAll(command, "/var/lib/phpanel/bin", binDir)
}

// writeRollbackCheck installs a stub phpanel-agent-tool in binDir whose
// check-rollback exits with code.
func writeRollbackCheck(t *testing.T, binDir string, code int) {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = check-rollback ] || exit 64\nexit %d\n", code)
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "phpanel-agent-tool"), []byte(script), 0o755))
}

func TestRenderAgentInstaller_RollbackIsOneShot(t *testing.T) {
	dir := t.TempDir()
	writeRollbackCheck(t, dir, 0)
	path := filepath.Join(dir, "phpanel-agent")
	previous := path + ".prev"
	require.NoError(t, os.WriteFile(path, []byte("failed version"), 0o755))
	require.NoError(t, os.WriteFile(previous, []byte("previous version"), 0o755))
	command := installerRollbackCommand(t, dir)
	logPath := filepath.Join(dir, "systemctl.log")
	run := func() ([]byte, error) {
		cmd := exec.Command("sh", "-c", `systemctl() { printf '%s\n' "$*" >> "$TEST_SYSTEMCTL_LOG"; }; `+command)
		cmd.Env = append(os.Environ(), "TEST_SYSTEMCTL_LOG="+logPath)
		return cmd.CombinedOutput()
	}
	output, err := run()
	require.NoError(t, err, "%s", output)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "previous version", string(got))
	_, err = os.Stat(previous)
	require.ErrorIs(t, err, os.ErrNotExist, "consume the backup so a failing old version cannot loop forever")
	log, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.Equal(t, "reset-failed phpanel-agent.service\n--no-block start phpanel-agent.service\n", string(log))

	// A second failure must leave the service failed without resetting its
	// start limit or scheduling another start.
	output, err = run()
	require.NoError(t, err, "%s", output)
	after, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.Equal(t, string(log), string(after))
}

func TestRenderAgentInstaller_RollbackRestoreFailureDoesNotRestart(t *testing.T) {
	dir := t.TempDir()
	writeRollbackCheck(t, dir, 0)
	path := filepath.Join(dir, "phpanel-agent")
	require.NoError(t, os.WriteFile(path, []byte("failed version"), 0o755))
	require.NoError(t, os.WriteFile(path+".prev", []byte("previous version"), 0o755))
	cmd := exec.Command("sh", "-c", `mv() { return 1; }; cp() { return 1; }; systemctl() { echo unexpected-restart; }; `+installerRollbackCommand(t, dir))
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.NotContains(t, string(output), "unexpected-restart")
	for name, want := range map[string]string{path: "failed version", path + ".prev": "previous version"} {
		got, err := os.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}

func TestRenderAgentInstaller_RollbackRefusedByStateCheck(t *testing.T) {
	dir := t.TempDir()
	writeRollbackCheck(t, dir, 1)
	path := filepath.Join(dir, "phpanel-agent")
	require.NoError(t, os.WriteFile(path, []byte("failed version"), 0o755))
	require.NoError(t, os.WriteFile(path+".prev", []byte("previous version"), 0o755))
	cmd := exec.Command("sh", "-c", `systemctl() { echo unexpected-restart; }; `+installerRollbackCommand(t, dir))
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(output), "Rollback refused")
	assert.NotContains(t, string(output), "unexpected-restart")
	for name, want := range map[string]string{path: "failed version", path + ".prev": "previous version"} {
		got, err := os.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}

func TestRenderAgentInstaller_RetryClearsStartLimit(t *testing.T) {
	body, err := service.RenderAgentInstaller(baseInstallerInputs())
	require.NoError(t, err)
	_, function, ok := strings.Cut(string(body), "start_service() {\n")
	require.True(t, ok)
	function, _, ok = strings.Cut(function, "\n}\n")
	require.True(t, ok)
	cmd := exec.Command("bash", "-c", `set -euo pipefail
limited=yes
systemctl() {
  if [ "$1" = reset-failed ]; then limited=no; fi
  if [ "$1" = restart ] && [ "$limited" = yes ]; then return 1; fi
  printf '%s\n' "$*"
}
`+function)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	assert.Contains(t, string(output), "reset-failed phpanel-agent.service\nrestart phpanel-agent.service\n")
}
