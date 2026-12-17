package service

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
)

// Use the version stamped by the agent release job. The panel may be a
// different version from its downloadable agent. Never execute that file.
var staticAgentVersion = regexp.MustCompile(`^v?([0-9]{1,9})\.([0-9]{1,9})\.[0-9]{1,9}([~+-][0-9A-Za-z.~+-]*)?$`)

func staticAgentBuild(info *debug.BuildInfo) bool {
	if info.Path != "github.com/pidginhost/ph-panel-agent/cmd/agent" {
		return false
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != "amd64" {
		return false
	}
	flags := settings["-ldflags"]
	// Only accept the unquoted release format with a single assignment.
	if strings.ContainsAny(flags, "'\"\\") || strings.Count(flags, "main.version=") != 1 {
		return false
	}
	words := strings.Fields(flags)
	for i, w := range words {
		if i == 0 || words[i-1] != "-X" || !strings.HasPrefix(w, "main.version=") {
			continue
		}
		m := staticAgentVersion.FindStringSubmatch(strings.TrimPrefix(w, "main.version="))
		if m == nil {
			return false
		}
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		// Match the static profile downgrade floor in the agent.
		return major > 1 || (major == 1 && minor >= 6)
	}
	return false
}

func openStaticAgent(path string) (*os.File, error) {
	f, err := os.Open(path) // #nosec G304 -- configured agent download path.
	if err != nil {
		return nil, fmt.Errorf("open agent: %w", err)
	}
	info, err := buildinfo.Read(f)
	if err != nil || !staticAgentBuild(info) {
		_ = f.Close()
		return nil, errors.New("static profile requires a Linux amd64 agent release >= 1.6.0")
	}
	return f, nil
}

func SupportsStaticAgent(path string) bool {
	f, err := openStaticAgent(path)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// Hash the same open file whose build metadata we checked. A package
// replacement between validation and download then fails the script's pin.
func StaticAgentSHA256(path string) (string, error) {
	f, err := openStaticAgent(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash static agent: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
