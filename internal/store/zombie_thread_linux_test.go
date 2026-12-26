//go:build linux

package store

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const exitMainThreadEnv = "RECADO_TEST_EXIT_MAIN_THREAD"

// init runs in a helper process on the main OS thread, before the test
// framework can move the main goroutine to another thread.
func init() {
	if os.Getenv(exitMainThreadEnv) == "" {
		return
	}
	runtime.LockOSThread()
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		close(ready)
		for {
			time.Sleep(time.Hour)
		}
	}()
	<-ready
	// Exit only this thread, leaving the process and its other thread running.
	syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
	os.Exit(2)
}

func TestMainThreadEndedWhileAnotherThreadRunsIsNotAZombie(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), exitMainThreadEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := cmd.Process.Pid
	waitForMainThreadZombie(t, pid)

	a := Agent{
		ID:        "gone-main-thread",
		Harness:   "fake",
		PID:       pid,
		ProcStart: ProcessStartID(pid),
		Started:   time.Now().UTC(),
	}
	if observeProcess(pid).zombie {
		t.Errorf("observeProcess(%d).zombie = true, want false while another thread runs", pid)
	}
	if !a.Live() {
		t.Errorf("Live() = false for pid %d, want true while another thread runs", pid)
	}
}

// waitForMainThreadZombie waits until pid's main thread has ended while another
// thread keeps the process alive: /proc/PID/stat reports state Z and more than
// one thread.
func waitForMainThreadZombie(t *testing.T, pid int) {
	t.Helper()
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	deadline := time.Now().Add(10 * time.Second)
	var last string
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			last = string(data)
			end := strings.LastIndexByte(last, ')')
			if end >= 0 {
				fields := strings.Fields(last[end+1:])
				if len(fields) > 17 && fields[0] == "Z" {
					threads, convErr := strconv.Atoi(fields[17])
					if convErr == nil && threads > 1 {
						return
					}
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d never had a zombie main thread with another thread running; last stat: %q", pid, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
