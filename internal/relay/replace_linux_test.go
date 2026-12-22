package relay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

const busyThreadsEnv = "RECADO_TEST_BUSY_THREADS"

// busyThreads is how many threads the helper keeps running at once: far more
// than the cores, so that they take a while to all stop.
const busyThreads = 16

// TestBusyThreadsHelper is the process TestFreezeLeavesNoThreadRunning freezes.
func TestBusyThreadsHelper(t *testing.T) {
	if os.Getenv(busyThreadsEnv) == "" {
		t.Skip("a helper process for another test")
	}
	runtime.GOMAXPROCS(busyThreads + 1)
	for range busyThreads {
		go func() {
			runtime.LockOSThread()
			for n := 0; ; n++ {
			}
		}()
	}
	// Ends by itself should the test die without killing it.
	time.Sleep(time.Minute)
	os.Exit(0)
}

// threadStates reads the state letter of every thread of process pid.
func threadStates(t *testing.T, pid int) string {
	t.Helper()
	stats, err := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*/stat")
	if err != nil {
		t.Fatal(err)
	}
	var states []byte
	for _, stat := range stats {
		data, err := os.ReadFile(stat)
		if err != nil {
			continue // the thread has ended
		}
		// The state follows the command, which is in parentheses.
		states = append(states, data[bytes.LastIndexByte(data, ')')+2])
	}
	return string(states)
}

// What setup sees of a frozen Relay holds only if none of it can still run.
func TestFreezeLeavesNoThreadRunning(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "-test.run=^TestBusyThreadsHelper$")
	helper.Env = append(os.Environ(), busyThreadsEnv+"=1")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	pid := helper.Process.Pid
	waitBusy := func(threads int) {
		t.Helper()
		err := waitFor(10*time.Second, func() (bool, error) {
			return bytes.Count([]byte(threadStates(t, pid)), []byte("R")) >= threads, nil
		})
		if err != nil {
			t.Fatalf("the helper never ran %d threads: %q", threads, threadStates(t, pid))
		}
	}
	waitBusy(busyThreads)
	for i := range 50 {
		thaw, err := freeze(pid)
		if err != nil {
			t.Fatal(err)
		}
		states := threadStates(t, pid)
		thaw()
		if bytes.Count([]byte(states), []byte("T")) != len(states) || states == "" {
			t.Fatalf("freeze %d: thread states %q, want every one stopped (T)", i, states)
		}
		waitBusy(1)
	}
}
