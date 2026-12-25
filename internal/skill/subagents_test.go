package skill

import (
	"strings"
	"testing"
)

func TestSubagentsGuideDocumentsSessionFlag(t *testing.T) {
	for _, want := range []string{
		"--session NAME",
		"launch from outside\n  Rex",
		"REX_BLOCK is not set; run from a Rex terminal or pass --session NAME",
		"main\n  checkout, not `--cwd`",
	} {
		if !strings.Contains(SubagentsGuide, want) {
			t.Errorf("SubagentsGuide does not contain %q", want)
		}
	}
}
