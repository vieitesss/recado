package shell_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/state"
)

func TestDeleteTempDirScriptRefusesEmptyOrInvalidSuffix(t *testing.T) {
	home := t.TempDir()
	tmpRoot := filepath.Join(home, filepath.FromSlash(state.TempDirRel))
	keep := filepath.Join(tmpRoot, "abc123")
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	script := shell.DeleteTempDirScript()
	for _, suffix := range []string{"", "abc", "ABCDEF", "../abc12", "abc-12"} {
		cmd := exec.Command("/bin/sh", "-c", script, "sh", suffix)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("suffix %q: script exited 0; output:\n%s", suffix, out)
		}
		if !strings.Contains(string(out), "refusing") {
			t.Fatalf("suffix %q output = %q, want refusal", suffix, out)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("suffix %q removed sibling tmp dir: %v", suffix, err)
		}
	}
}
