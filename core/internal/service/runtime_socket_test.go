package service

import (
	"strings"
	"testing"
	"text/template"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// The agent places every tenant runtime socket itself and refuses a
// definition whose socket_path renders anywhere else. The panel therefore
// carries no socket path of its own and pushes the one template both agent
// generations render to the agent's fixed layout: <SocketDir>/<Username>.sock.
func TestRuntimeToProtoPushesAgentSocketLayout(t *testing.T) {
	def := runtimeToProto(&models.Runtime{Name: "php", Version: "8.5", SocketType: "unix"})
	if def.SocketPath != "{{.SocketDir}}/{{.Username}}.sock" {
		t.Fatalf("socket_path = %q, want the agent layout template", def.SocketPath)
	}

	tmpl, err := template.New("socket").Parse(def.SocketPath)
	if err != nil {
		t.Fatalf("parse socket_path template: %v", err)
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, struct{ SocketDir, Username string }{"/run/phpanel/alice", "alice"}); err != nil {
		t.Fatalf("render socket_path: %v", err)
	}
	if out.String() != "/run/phpanel/alice/alice.sock" {
		t.Fatalf("socket_path renders to %q", out.String())
	}
}

func TestRuntimeToProtoOmitsSocketWithoutUnixSocket(t *testing.T) {
	for _, socketType := range []string{"none", "tcp", "stdio", ""} {
		def := runtimeToProto(&models.Runtime{Name: "static", Version: "1", SocketType: socketType})
		if def.SocketPath != "" {
			t.Errorf("socket_type %q: socket_path = %q, want empty", socketType, def.SocketPath)
		}
	}
}
