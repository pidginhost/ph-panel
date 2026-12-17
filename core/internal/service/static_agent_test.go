package service

import (
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStaticAgentBuild(t *testing.T) {
	for flags, ok := range map[string]bool{
		"-s -w -X main.version=1.6.0 -X main.buildHash=x": true,
		"-X main.version=v1.10.0":                         true,
		"-X main.version=1.6.0~rc.1":                      true,
		"-X main.version=1.5.0-67-gabcdef":                false,
		"-X main.version=dev":                             false,
		"-X main.version=1.6.0 -X main.version=1.4.0":     false,
		"": false,
	} {
		info := &debug.BuildInfo{Path: "github.com/pidginhost/ph-panel-agent/cmd/agent", Settings: []debug.BuildSetting{{Key: "-ldflags", Value: flags}, {Key: "GOARCH", Value: "amd64"}, {Key: "GOOS", Value: "linux"}}}
		require.Equal(t, ok, staticAgentBuild(info), flags)
		info.Path = "github.com/pidginhost/ph-panel-agent/cmd/agent-tools/phpanel-agent-tool"
		require.False(t, staticAgentBuild(info))
	}
	require.False(t, SupportsStaticAgent(""))
}
