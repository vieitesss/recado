package launch_test

import (
	"strings"
	"testing"
)

func TestLaunchWrapsSubagentInSharedMemorySlice(t *testing.T) {
	f := newFixture(t)

	stdout, stderr, code := f.runWithStdin("Build the widget.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch exit code = %d, want 0; stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)
	suffix := resp.Name[len(resp.Name)-6:]

	wantSet := "--user set-property --runtime recado-subagents.slice MemoryMax=60% MemorySwapMax=2G"
	if got := strings.TrimSpace(f.readLog("systemctl.log")); got != wantSet {
		t.Fatalf("systemctl call = %q, want %q", got, wantSet)
	}
	runLog := f.readLog("systemd-run.log")
	scopeLine := ""
	for _, line := range strings.Split(runLog, "\n") {
		if strings.Contains(line, "--property=OOMPolicy=continue") {
			scopeLine = line
			break
		}
	}
	if scopeLine == "" {
		t.Fatalf("no OOMPolicy=continue systemd-run call in log:\n%s", runLog)
	}
	for _, want := range []string{
		"--scope",
		"--slice=recado-subagents.slice",
		"--unit=recado-" + suffix,
		"--property=OOMPolicy=continue",
	} {
		if !strings.Contains(scopeLine, want) {
			t.Fatalf("scope call missing %q: %s", want, scopeLine)
		}
	}
}
