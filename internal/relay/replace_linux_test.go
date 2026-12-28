package relay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/store"
)

const (
	busyThreadsEnv = "RECADO_TEST_BUSY_THREADS"
	relayHelperEnv = "RECADO_TEST_RELAY_HELPER"
	relayBeatEnv   = "RECADO_TEST_RELAY_BEAT"
)

func TestMain(m *testing.M) {
	if lockPath := os.Getenv(relayHelperEnv); lockPath != "" {
		lock, err := store.LockFile(lockPath, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			os.Exit(2)
		}
		if err := writeRecord(lock); err != nil {
			os.Exit(2)
		}
		if os.Getenv(busyThreadsEnv) != "" {
			runtime.GOMAXPROCS(busyThreads + 1)
			for range busyThreads {
				go func() {
					runtime.LockOSThread()
					for n := 0; ; n++ {
					}
				}()
			}
		}
		if beat := os.Getenv(relayBeatEnv); beat != "" {
			go func() {
				for n := 0; ; n++ {
					_ = os.WriteFile(beat, []byte(strconv.Itoa(n)+"\n"), 0o600)
					time.Sleep(5 * time.Millisecond)
				}
			}()
		}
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

// startRelayHelper starts a process that holds the instance lock and is
// identified as the rpi relay, and waits until its record is readable.
func startRelayHelper(t *testing.T, lockPath string) *exec.Cmd {
	t.Helper()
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
		recorded, start := readRecord(lockPath)
		return recorded == pid && start != "" && store.ProcessStartID(pid) == start && isRelay(pid, "rpi", lockPath), nil
	}); err != nil {
		t.Fatalf("the helper never became the recorded relay: %v", err)
	}
	return cmd
}

// countIdentification counts the checks that tell whether a process is the
// Relay and the searches that look for it among lock file openers.
func countIdentification(t *testing.T) (checks, openers func() int) {
	t.Helper()
	oldCheck, oldOpeners := checkRelay, listLockOpeners
	t.Cleanup(func() {
		checkRelay, listLockOpeners = oldCheck, oldOpeners
	})
	c, o := 0, 0
	checkRelay = func(pid int, machine, lockPath string) bool {
		c++
		return oldCheck(pid, machine, lockPath)
	}
	listLockOpeners = func(lockPath string) ([]int, error) {
		o++
		return oldOpeners(lockPath)
	}
	return func() int { return c }, func() int { return o }
}

// Enroll asks the lock record whether its Relay is stopped before identifying
// it, so a send beside a running Relay does not pay for the identification.
func TestEnrollBesideARunningRelayNeverIdentifiesIt(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = startRelayHelper(t, base+".lock")
	checks, openers := countIdentification(t)
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if checks() != 0 || openers() != 0 {
		t.Fatalf("Enroll beside a running Relay identified it: isRelay %d, lockOpeners %d", checks(), openers())
	}
}

// Enroll still thaws a Relay whose record says it is stopped, after identifying
// it under the freeze lock.
func TestEnrollThawsAStoppedRelayFromItsRecord(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	helper := startRelayHelper(t, base+".lock")
	pid := helper.Process.Pid
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err := waitFor(10*time.Second, func() (bool, error) { return threadsStopped(pid) }); err != nil {
		t.Fatalf("the helper never stopped: %v", err)
	}
	checks, openers := countIdentification(t)
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if err := waitFor(10*time.Second, func() (bool, error) {
		stopped, err := threadsStopped(pid)
		return !stopped, err
	}); err != nil {
		t.Fatalf("Enroll did not thaw the stopped Relay: %v", err)
	}
	if checks() == 0 {
		t.Error("Enroll thawed a Relay without identifying it")
	}
	if openers() != 0 {
		t.Errorf("Enroll searched with lockOpeners %d times", openers())
	}
}

// A setup killed after it marked the Relay it was freezing can die before every
// thread of the Relay has stopped. Enroll still has to thaw it.
func TestEnrollThawsARelayAFreezeLeftStopping(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := base + ".lock"
	beatPath := filepath.Join(filepath.Dir(base), "beat")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "relay", "rpi")
	helper.Env = append(os.Environ(),
		relayHelperEnv+"="+lockPath,
		busyThreadsEnv+"=1",
		relayBeatEnv+"="+beatPath,
	)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	pid := helper.Process.Pid
	var start string
	if err := waitFor(10*time.Second, func() (bool, error) {
		recorded, recordedStart := readRecord(lockPath)
		start = recordedStart
		_, beatErr := os.ReadFile(beatPath)
		return recorded == pid && recordedStart != "" && store.ProcessStartID(pid) == recordedStart && isRelay(pid, "rpi", lockPath) && beatErr == nil, nil
	}); err != nil {
		t.Fatalf("the helper never became a recorded, running relay: %v", err)
	}
	readBeat := func() int {
		data, err := os.ReadFile(beatPath)
		if err != nil {
			return -1
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return -1
		}
		return n
	}
	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	for attempt := range 10 {
		// What a setup killed while freezing left behind.
		if err := os.WriteFile(base+".freeze", []byte(strconv.Itoa(pid)+" "+start+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		if err := r.Enroll("rpi", "manager"); err != nil {
			t.Fatal(err)
		}
		beat := readBeat()
		if err := waitFor(freezeWait, func() (bool, error) {
			return readBeat() > beat, nil
		}); err != nil {
			t.Fatalf("attempt %d: Enroll left the relay stopped", attempt)
		}
	}
}

// A record naming a PID that has since been reused must not let Enroll thaw a
// process that merely looks like the Relay now.
func TestEnrollDoesNotThawAReusedPID(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	helper := startRelayHelper(t, base+".lock")
	pid := helper.Process.Pid
	start := store.ProcessStartID(pid)
	if start == "" {
		t.Skip("this system does not identify a process start")
	}
	if err := os.WriteFile(base+".lock", []byte(strconv.Itoa(pid)+" "+start+"-earlier\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err := waitFor(10*time.Second, func() (bool, error) { return threadsStopped(pid) }); err != nil {
		t.Fatalf("the helper never stopped: %v", err)
	}

	r := Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if stopped, err := threadsStopped(pid); err != nil || !stopped {
		t.Fatalf("Enroll thawed a process whose recorded start no longer matches: stopped=%t, %v", stopped, err)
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
