package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubStepSummaryKeepsAnErrorInItsTableCell(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.md")
	message := "launch flow: unexpected status 502: a | b\nsecond line\n"

	err := writeGitHubStepSummary(path, []FlowRunResult{{FlowID: "f1", Status: "error", ErrorMessage: &message}})
	if err != nil {
		t.Fatal(err)
	}

	summary, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "| `f1` | error | 0ms | launch flow: unexpected status 502: a \\| b second line |\n"
	if !strings.HasSuffix(string(summary), "|-------|\n"+want) {
		t.Errorf("summary:\n%s", summary)
	}
}
