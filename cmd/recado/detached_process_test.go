package main

import (
	"os"
	osExec "os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A Relay or Peer listener that recado starts is no child of the test, so these
// find it by the binary it runs.

// processesRunning is "PID args" of every process started from the binary at
// bin.
func processesRunning(t *testing.T, bin string) []string {
	t.Helper()
	out, err := osExec.Command("ps", "-ww", "-axo", "pid=,args=").Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	var running []string
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		_, args, _ := strings.Cut(line, " ")
		args = strings.TrimSpace(args)
		if strings.HasPrefix(args, bin+" ") || strings.HasPrefix(args, resolvedPath(bin)+" ") {
			running = append(running, line)
		}
	}
	return running
}

// waitForExit waits until no process runs bin. A failure shows the log at
// logPath, if one is given.
func waitForExit(t *testing.T, bin, logPath string) {
	t.Helper()
	deadline := time.Now().Add(replaceWait)
	for {
		left := processesRunning(t, bin)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(logPath)
			t.Fatalf("still running after %s: %q; log: %s", replaceWait, left, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stopAtCleanup kills, when the test ends, every process still running bin, and
// waits for it to end.
func stopAtCleanup(t *testing.T, bin string) {
	t.Cleanup(func() {
		for _, process := range processesRunning(t, bin) {
			field, _, _ := strings.Cut(process, " ")
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatalf("ps: %q: %v", process, err)
			}
			// Either may find it gone already; waitForExit is the check.
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		waitForExit(t, bin, "")
	})
}
