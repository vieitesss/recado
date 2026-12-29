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

func TestSubagentsGuideDocumentsQuotaDialog(t *testing.T) {
	for _, want := range []string{
		"Quota limit reached",
		"rex [-S MACHINE] send-key -s BLOCK -b BLOCK escape",
		"never press Enter",
		"paid upgrade",
		"type a line in its terminal",
		"do not reach it there",
	} {
		if !strings.Contains(SubagentsGuide, want) {
			t.Errorf("SubagentsGuide does not contain %q", want)
		}
	}
}

func TestSubagentsGuideDocumentsPlacementLimits(t *testing.T) {
	for _, want := range []string{
		"3 GB per Subagent",
		"60% of RAM and 2 GB of swap",
		"OOMPolicy=continue",
		"systemd-run",
		"TMPDIR",
		"~/.cache/recado/tmp/<suffix>",
	} {
		if !strings.Contains(SubagentsGuide, want) {
			t.Errorf("SubagentsGuide does not contain %q", want)
		}
	}
}

func TestSubagentsGuideDocumentsWaitAfter(t *testing.T) {
	for _, want := range []string{
		"--after ID",
		"up to and including ID",
		"matching no completion",
		"existing report",
	} {
		if !strings.Contains(SubagentsGuide, want) {
			t.Errorf("SubagentsGuide does not contain %q", want)
		}
	}
}
