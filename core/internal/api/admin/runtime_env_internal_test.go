package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRuntimeEnvAcceptsAgentNames(t *testing.T) {
	for _, env := range []map[string]string{
		nil,
		{},
		{"PATH": "/usr/local/bin:/usr/bin", "LANG": "C.UTF-8"},
		{"_PRIVATE": "", "A1": "{{.HomeDir}}/app"},
		{strings.Repeat("K", 128): "v"},
		// Definition env is the operator's; the agent only refuses loader
		// variables in tenant env, which the panel never sets.
		{"LD_PRELOAD": "/usr/lib/x86_64-linux-gnu/libjemalloc.so.2"},
	} {
		if code := validateRuntimeEnv(env); code != "" {
			t.Errorf("validateRuntimeEnv(%v) = %q, want accepted", env, code)
		}
	}
}

func TestValidateRuntimeEnvRejectsWhatTheAgentRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		code string
	}{
		"empty name":        {env: map[string]string{"": "v"}, code: "invalid_env_name"},
		"leading digit":     {env: map[string]string{"1ABC": "v"}, code: "invalid_env_name"},
		"dash":              {env: map[string]string{"BAD-KEY": "v"}, code: "invalid_env_name"},
		"space":             {env: map[string]string{"A B": "v"}, code: "invalid_env_name"},
		"equals":            {env: map[string]string{"A=B": "v"}, code: "invalid_env_name"},
		"non-ascii":         {env: map[string]string{"ÄB": "v"}, code: "invalid_env_name"},
		"newline in name":   {env: map[string]string{"A\nB": "v"}, code: "invalid_env_name"},
		"name over 128":     {env: map[string]string{strings.Repeat("K", 129): "v"}, code: "invalid_env_name"},
		"NUL in value":      {env: map[string]string{"GOOD": "a\x00b"}, code: "invalid_env_value:GOOD"},
		"CR in value":       {env: map[string]string{"GOOD": "a\rb"}, code: "invalid_env_value:GOOD"},
		"LF in value":       {env: map[string]string{"GOOD": "a\nlisten = /tmp/x"}, code: "invalid_env_value:GOOD"},
		"one bad among two": {env: map[string]string{"OK": "v", "NOT-OK": "v"}, code: "invalid_env_name"},
	} {
		if got := validateRuntimeEnv(tc.env); !strings.HasPrefix(got, tc.code) {
			t.Errorf("%s: validateRuntimeEnv = %q, want %q", name, got, tc.code)
		}
	}
}

// A zero Handler has no repository, so the 422 proves the payload is refused
// before anything is written or pushed to agents.
func TestCreateRuntimeRejectsInvalidEnv(t *testing.T) {
	h := &Handler{}
	for _, env := range []map[string]string{
		{"BAD-KEY": "v"},
		{"GOOD": "line\nbreak"},
	} {
		body, err := json.Marshal(map[string]any{"name": "php", "version": "8.4", "env": env})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.CreateRuntime(rec, httptest.NewRequest(http.MethodPost, "/runtimes", bytes.NewReader(body)))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("env %q: got %d %s, want 422", env, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "line") {
			t.Errorf("env %q: the error echoes the value", env)
		}
	}
}
