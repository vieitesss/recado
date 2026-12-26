//go:build linux || darwin

package store

import (
	"os/exec"
	"testing"
	"time"
)

func TestZombieProcessIsNotLive(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitForZombie(t, cmd.Process.Pid)

	a := Agent{
		ID:        "zombie-1",
		Harness:   "fake",
		PID:       cmd.Process.Pid,
		ProcStart: ProcessStartID(cmd.Process.Pid),
		Started:   time.Now().UTC(),
	}
	if a.Live() {
		t.Fatalf("Live() = true for zombie pid %d", a.PID)
	}
}

func waitForZombie(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !isZombie(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d did not become a zombie", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
