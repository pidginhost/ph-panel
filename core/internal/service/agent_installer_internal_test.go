package service

import (
	"os/exec"
	"regexp"
	"testing"
)

// shellQuote must turn any string into one inert shell word: bash reads
// back exactly the input, and nothing in it runs.
func TestShellQuoteIsInert(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("required test command bash is unavailable: %v", err)
	}
	for _, value := range []string{
		"",
		"plain",
		"it's",
		"'",
		"''",
		"$(echo pwned)",
		"`echo pwned`",
		"${HOME}",
		`back\slash`,
		"line\nbreak",
		`"; echo pwned; "`,
		"'; echo pwned; '",
	} {
		out, err := exec.Command("bash", "-c", "printf '%s' "+shellQuote(value)).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: bash: %v\n%s", value, err, out)
		}
		if string(out) != value {
			t.Errorf("%q came back as %q", value, out)
		}
	}
	if got := shellQuote(9090); got != "'9090'" {
		t.Errorf("shellQuote(9090) = %s", got)
	}
}

// Every value the template prints goes through the sh helper. A bare
// {{ .Field }} would put that value into the script unquoted.
func TestInstallScriptQuotesEveryValue(t *testing.T) {
	actions := regexp.MustCompile(`{{-?\s*(.*?)\s*-?}}`).FindAllStringSubmatch(installScript, -1)
	if len(actions) == 0 {
		t.Fatal("install script has no template actions")
	}
	control := regexp.MustCompile(`^(if|with|end|else)\b`)
	quoted := regexp.MustCompile(`^sh (\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	for _, action := range actions {
		body := action[1]
		if !control.MatchString(body) && !quoted.MatchString(body) {
			t.Errorf("template action {{ %s }} prints a value without sh", body)
		}
	}
}
