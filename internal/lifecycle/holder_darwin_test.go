//go:build darwin

package lifecycle

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHoldsLockFindsANonASCIIPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "José 状態")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `exec 3<"$1"; echo ready; exec sleep 60`, "sh", lockPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper printed %q, %v; want ready", line, err)
	}
	pid := cmd.Process.Pid
	held, err := HoldsAnyLock(pid, []string{lockPath})
	if err != nil || !held {
		t.Errorf("HoldsAnyLock = %v, %v; want true, nil", held, err)
	}
	if !HoldsLock(pid, lockPath) {
		t.Error("HoldsLock = false, want true")
	}
}
