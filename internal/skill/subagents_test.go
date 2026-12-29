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
		"macOS\nhas no limits",
		"1024 tasks",
		"25% of the Machine's RAM",
		"Resource temporarily unavailable",
		"signal 9",
		"exit status 137",
		"/tmp",
		"2 GB of swap",
		"60% of RAM",
		"15% reserve",
		"shared cap only",
		"systemd-run",
		"without limits",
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
