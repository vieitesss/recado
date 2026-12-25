package launch_test

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"testing"
)

func TestLaunchHelpDocumentsAgentIDFormat(t *testing.T) {
	f := newFixture(t)
	stdout, stderr, code := f.run("launch", "--help")
	if code != 0 {
		t.Fatalf("launch --help exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "subagent-<stage>-<suffix>")
	assertContains(t, stdout, "subagent-adhoc-<suffix>")
	assertContains(t, stdout, "6 random lowercase letters or digits")
	assertContains(t, stdout, "SUBAGENT_REGISTER_TIMEOUT_MS")
	assertNotContains(t, stdout, "SUBAGENT_REGISTER_POLLS")
	assertNotContains(t, stdout, "<pid>")
}

func TestLaunchAgentIDsAreRandomAndValid(t *testing.T) {
	f := newFixture(t)
	idPattern := regexp.MustCompile(`^subagent-(build|adhoc)-[a-z0-9]{6}$`)
	oldPIDName := fmt.Sprintf("subagent-%s-%d", "build", os.Getpid())
	seen := map[string]bool{}

	for i := 0; i < 8; i++ {
		args := []string{"launch", "--host", "local", "--stage", "build", "--item", fmt.Sprintf("widget-%d", i)}
		if i >= 4 {
			args = []string{"launch", "--host", "local", "--item", fmt.Sprintf("widget-%d", i)}
		}
		stdout, stderr, code := f.runWithStdin("Random id.\n", args...)
		if code != 0 {
			t.Fatalf("launch %d exit = %d, stderr:\n%s", i, code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		if !idPattern.MatchString(resp.Name) {
			t.Fatalf("launch %d name = %q, want subagent-(build|adhoc)-[a-z0-9]{6}", i, resp.Name)
		}
		if resp.Name == oldPIDName {
			t.Fatalf("launch %d name = %q, still derived from PID", i, resp.Name)
		}
		if seen[resp.Name] {
			t.Fatalf("launch %d reused name %q", i, resp.Name)
		}
		seen[resp.Name] = true
		if out, err := exec.Command("git", "check-ref-format", "--branch", resp.Name).CombinedOutput(); err != nil {
			t.Fatalf("name %q is not a valid branch name: %v: %s", resp.Name, err, out)
		}
	}
}
