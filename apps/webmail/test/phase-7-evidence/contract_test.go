package phase7evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var evidenceStages = []string{
	"smime",
	"openpgp",
	"scheduled-send",
	"mdn-receipts",
}

func TestGitignoreKeepsRawEvidenceArtifactsLocal(t *testing.T) {
	t.Parallel()

	body, err := os.ReadFile(".gitignore")
	require.NoError(t, err)

	for _, want := range []string{
		"*",
		"!*/",
		"!README.md",
		"!.gitignore",
		"!contract_test.go",
	} {
		require.Contains(t, strings.Split(strings.TrimSpace(string(body)), "\n"), want)
	}
}

func TestStageReadmesDeclareRequiredEnvelope(t *testing.T) {
	t.Parallel()

	for _, stage := range evidenceStages {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()

			body, err := os.ReadFile(filepath.Join(stage, "README.md"))
			require.NoError(t, err)

			for _, field := range []string{
				"PANEL_SHA=",
				"AGENT_SHA=",
				"HOST=",
				"CAPTURED_AT=",
			} {
				require.Contains(t, string(body), field)
			}
		})
	}
}

func TestRootReadmeListsEveryEvidenceStage(t *testing.T) {
	t.Parallel()

	body, err := os.ReadFile("README.md")
	require.NoError(t, err)

	for _, stage := range evidenceStages {
		require.Contains(t, string(body), "`"+stage+"/`")
	}
}
