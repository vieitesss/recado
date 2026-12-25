package relay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/store"
)

const (
	busyThreadsEnv = "RECADO_TEST_BUSY_THREADS"
	relayHelperEnv = "RECADO_TEST_RELAY_HELPER"
)

func TestMain(m *testing.M) {
	if lockPath := os.Getenv(relayHelperEnv); lockPath != "" {
		lock, err := store.LockFile(lockPath, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			os.Exit(2)
		}
		_ = lock
		time.Sleep(time.Minute)
		return
	}
	os.Exit(m.Run())
}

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

// A freeze that times out is thawed and looked at again, not left frozen.
func TestReplacementThawsAndLooksAgainWhenFreezeTimesOut(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := base + ".lock"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "relay", "rpi")
	cmd.Env = append(os.Environ(), relayHelperEnv+"="+lockPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := cmd.Process.Pid
	if err := waitFor(10*time.Second, func() (bool, error) {
		held, err := lockHeld(lockPath)
		return held && isRelay(pid, "rpi", lockPath), err
	}); err != nil {
		t.Fatalf("the helper never became the relay: %v", err)
	}

	oldFreeze := freezeProcess
	t.Cleanup(func() { freezeProcess = oldFreeze })
	calls := 0
	freezeProcess = func(pid int) (func(), error) {
		calls++
		if calls == 2 {
			if err := waitFor(freezeWait, func() (bool, error) {
				stopped, err := threadsStopped(pid)
				return !stopped, err
			}); err != nil {
				t.Error("the replacement did not thaw the relay before looking again")
			}
		}
		thaw, err := freeze(pid)
		if calls == 1 && err == nil {
			return thaw, errTimeout
		}
		return thaw, err
	}
	r := Relay{Delivery: &deliver.Service{Store: st}, StopWait: 10 * time.Second}
	end, err := r.stop("rpi", base, pid)
	if err != nil || end != killed {
		t.Fatalf("stop = %v, %v; want killed", end, err)
	}
	if calls != 2 {
		t.Errorf("freeze called %d times, want 2", calls)
	}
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
