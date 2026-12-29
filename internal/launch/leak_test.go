package launch_test

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// failOnLeaks fails t when a process whose command line names one of a
// fixture's directories is still alive about 2 seconds after the fixture's own
// cleanup, then kills it. A fixture calls it as soon as its directory exists,
// so that it runs after every cleanup registered later.
func failOnLeaks(t *testing.T, dirs ...string) {
	t.Helper()
	t.Cleanup(func() {
		deadline := time.Now().Add(2 * time.Second)
		leaked := processesNaming(t, dirs)
		for len(leaked) > 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			leaked = processesNaming(t, dirs)
		}
		if len(leaked) == 0 {
			return
		}
		var list strings.Builder
		for pid, command := range leaked {
			list.WriteString("\n  " + strconv.Itoa(pid) + " " + command)
		}
		t.Errorf("processes left running after the test:%s", list.String())
		for pid := range leaked {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func processesNaming(t *testing.T, dirs []string) map[int]string {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-ww", "-o", "pid=,args=").Output()
	if err != nil {
		t.Errorf("cannot look for leaked processes: ps: %v", err)
		return nil
	}
	found := map[int]string{}
	for line := range strings.Lines(string(out)) {
		id, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(id)
		if err != nil || pid == os.Getpid() {
			continue
		}
		if slices.ContainsFunc(dirs, func(dir string) bool { return strings.Contains(command, dir) }) {
			found[pid] = strings.TrimSpace(command)
		}
	}
	return found
}
