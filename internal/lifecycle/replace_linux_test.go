package lifecycle

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
	"github.com/vieitesss/recado/internal/testenv"
)

const (
	busyThreadsEnv = "RECADO_TEST_BUSY_THREADS"
	relayHelperEnv = "RECADO_TEST_RELAY_HELPER"
	relayBeatEnv   = "RECADO_TEST_RELAY_BEAT"
)

func streamStore(t testing.TB) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func paths(root, machine string) (string, error) {
	dir := filepath.Join(root, "relay")
	if err := os.MkdirAll(dir, store.DirMode); err != nil {
		return "", err
	}
	return filepath.Join(dir, machine), nil
}

// testInstance is the rpi relay instance the moved tests act on.
func testInstance(base string) Instance {
	return Instance{
		LockPath: base + ".lock",
		Args:     []string{"relay", "rpi"},
		Busy:     func(int, bool) (bool, error) { return false, nil },
	}
}

func TestMain(m *testing.M) {
	if lockPath := os.Getenv(relayHelperEnv); lockPath != "" {
		lock, err := store.LockFile(lockPath, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			os.Exit(2)
		}
		if err := WriteRecord(lock); err != nil {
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
	os.Exit(testenv.Run(m))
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
	inst := testInstance(base)
	pid := cmd.Process.Pid
	if err := waitFor(10*time.Second, func() (bool, error) {
		held, err := LockHeld(lockPath)
		return held && inst.isProcess(pid), err
	}); err != nil {
		t.Fatalf("the helper never became the relay: %v", err)
	}

	oldFreeze := freezeProcess
	t.Cleanup(func() { freezeProcess = oldFreeze })
	calls := 0
	freezeProcess = func(pid int, _ time.Duration) (func(), error) {
		calls++
		if calls == 2 {
			if err := waitFor(freezeWait, func() (bool, error) {
				stopped, err := threadsStopped(pid)
				return !stopped, err
			}); err != nil {
				t.Error("the replacement did not thaw the relay before looking again")
			}
		}
		thaw, err := freeze(pid, freezeWait)
		if calls == 1 && err == nil {
			return thaw, errTimeout
		}
		return thaw, err
	}
	inst.StopWait = 10 * time.Second
	end, err := inst.Stop(pid)
	if err != nil || end != EndingKilled {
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
	inst := Instance{LockPath: lockPath, Args: []string{"relay", "rpi"}}
	pid := cmd.Process.Pid
	if err := waitFor(10*time.Second, func() (bool, error) {
		recorded, start := ReadRecord(lockPath)
		return recorded == pid && start != "" && store.ProcessStartID(pid) == start && inst.isProcess(pid), nil
	}); err != nil {
		t.Fatalf("the helper never became the recorded relay: %v", err)
	}
	return cmd
}

// countIdentification counts the checks that tell whether a process is the
// Relay and the searches that look for it among lock file openers.
func countIdentification(t *testing.T) (checks, openers func() int) {
	t.Helper()
	oldCheck, oldOpeners := checkProcess, listLockOpeners
	t.Cleanup(func() {
		checkProcess, listLockOpeners = oldCheck, oldOpeners
	})
	c, o := 0, 0
	checkProcess = func(i Instance, pid int) bool {
		c++
		return oldCheck(i, pid)
	}
	listLockOpeners = func(lockPath string) ([]int, error) {
		o++
		return oldOpeners(lockPath)
	}
	return func() int { return c }, func() int { return o }
}

// ThawFromRecord asks the lock record whether its process is stopped before
// identifying it, so a command beside a running process does not pay for the
// identification.
func TestThawFromRecordBesideARunningRelayNeverIdentifiesIt(t *testing.T) {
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
	testInstance(base).ThawFromRecord()
	if checks() != 0 || openers() != 0 {
		t.Fatalf("ThawFromRecord beside a running Relay identified it: isProcess %d, lockOpeners %d", checks(), openers())
	}
}

// ThawFromRecord still thaws a process whose record says it is stopped, after
// identifying it under the freeze lock.
func TestThawFromRecordThawsAStoppedRelayFromItsRecord(t *testing.T) {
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
	testInstance(base).ThawFromRecord()
	if err := waitFor(10*time.Second, func() (bool, error) {
		stopped, err := threadsStopped(pid)
		return !stopped, err
	}); err != nil {
		t.Fatalf("ThawFromRecord did not thaw the stopped Relay: %v", err)
	}
	if checks() == 0 {
		t.Error("ThawFromRecord thawed a Relay without identifying it")
	}
	if openers() != 0 {
		t.Errorf("ThawFromRecord searched with lockOpeners %d times", openers())
	}
}

// A setup killed after it marked the Relay it was freezing can die before every
// thread of the Relay has stopped. ThawFromRecord still has to thaw it.
func TestThawFromRecordThawsARelayAFreezeLeftStopping(t *testing.T) {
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
	inst := testInstance(base)
	pid := helper.Process.Pid
	var start string
	if err := waitFor(10*time.Second, func() (bool, error) {
		recorded, recordedStart := ReadRecord(lockPath)
		start = recordedStart
		_, beatErr := os.ReadFile(beatPath)
		return recorded == pid && recordedStart != "" && store.ProcessStartID(pid) == recordedStart && inst.isProcess(pid) && beatErr == nil, nil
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
	for attempt := range 10 {
		// What a setup killed while freezing left behind.
		if err := os.WriteFile(base+".freeze", []byte(strconv.Itoa(pid)+" "+start+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		inst.ThawFromRecord()
		beat := readBeat()
		if err := waitFor(freezeWait, func() (bool, error) {
			return readBeat() > beat, nil
		}); err != nil {
			t.Fatalf("attempt %d: ThawFromRecord left the relay stopped", attempt)
		}
	}
}

// A record naming a PID that has since been reused must not let ThawFromRecord
// thaw a process that merely looks like the Relay now.
func TestThawFromRecordDoesNotThawAReusedPID(t *testing.T) {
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

	testInstance(base).ThawFromRecord()
	if stopped, err := threadsStopped(pid); err != nil || !stopped {
		t.Fatalf("ThawFromRecord thawed a process whose recorded start no longer matches: stopped=%t, %v", stopped, err)
	}
}

// The freeze mark is written before the pause starts, so a setup killed as it
// pauses still leaves proof of the stop that may be pending.
func TestFreezeMarkNamesTheRelayWhenThePauseStarts(t *testing.T) {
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
	oldFreeze := freezeProcess
	t.Cleanup(func() { freezeProcess = oldFreeze })
	atPause := ""
	freezeProcess = func(pid int, _ time.Duration) (func(), error) {
		data, err := os.ReadFile(freezeMarkPath(base))
		if err != nil {
			t.Errorf("no freeze mark when the pause starts: %v", err)
		} else {
			atPause = string(data)
		}
		return freeze(pid, freezeWait)
	}
	inst := testInstance(base)
	inst.StopWait = 10 * time.Second
	end, err := inst.Stop(pid)
	if err != nil || end != EndingKilled {
		t.Fatalf("stop = %v, %v; want killed", end, err)
	}
	if want := fmt.Sprintf("%d %s\n", pid, start); atPause != want {
		t.Errorf("freeze mark at the pause = %q, want %q", atPause, want)
	}
}

func requireNoFreezeMark(t *testing.T, base string) {
	t.Helper()
	if _, err := os.Stat(freezeMarkPath(base)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("freeze mark is still there: %v", err)
	}
}

// Whatever a replacement comes to, and however a stopped Relay is woken, the
// freeze mark is gone once the action ends.
func TestFreezeMarkIsRemovedAfterReplacementAndWaking(t *testing.T) {
	setup := func(t *testing.T) (*store.Store, string) {
		t.Helper()
		st := streamStore(t)
		base, err := paths(st.Root(), "rpi")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
			t.Fatal(err)
		}
		return st, base
	}
	markAndStop := func(t *testing.T, base string) *exec.Cmd {
		t.Helper()
		helper := startRelayHelper(t, base+".lock")
		pid := helper.Process.Pid
		start := store.ProcessStartID(pid)
		if start == "" {
			t.Skip("this system does not identify a process start")
		}
		if err := os.WriteFile(freezeMarkPath(base), []byte(strconv.Itoa(pid)+" "+start+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		if err := waitFor(10*time.Second, func() (bool, error) { return threadsStopped(pid) }); err != nil {
			t.Fatalf("the helper never stopped: %v", err)
		}
		return helper
	}

	t.Run("finished replacement", func(t *testing.T) {
		_, base := setup(t)
		helper := startRelayHelper(t, base+".lock")
		inst := testInstance(base)
		inst.StopWait = 10 * time.Second
		end, err := inst.Stop(helper.Process.Pid)
		if err != nil || end != EndingKilled {
			t.Fatalf("stop = %v, %v; want killed", end, err)
		}
		requireNoFreezeMark(t, base)
	})

	t.Run("replacement that lets the Relay go on", func(t *testing.T) {
		_, base := setup(t)
		helper := startRelayHelper(t, base+".lock")
		oldFreeze := freezeProcess
		t.Cleanup(func() { freezeProcess = oldFreeze })
		freezeProcess = func(pid int, _ time.Duration) (func(), error) {
			thaw, err := freeze(pid, freezeWait)
			if err == nil {
				err = errTimeout
			}
			return thaw, err
		}
		inst := testInstance(base)
		inst.StopWait = 10 * time.Second
		end, err := inst.freezeAndKill(helper.Process.Pid)
		if err != nil || end != EndingRunning {
			t.Fatalf("freezeAndKill = %v, %v; want running", end, err)
		}
		pid := helper.Process.Pid
		if err := waitFor(10*time.Second, func() (bool, error) {
			stopped, err := threadsStopped(pid)
			return !stopped, err
		}); err != nil {
			t.Fatalf("the Relay did not go on: %v", err)
		}
		requireNoFreezeMark(t, base)
	})

	t.Run("Thaw", func(t *testing.T) {
		_, base := setup(t)
		helper := markAndStop(t, base)
		pid := helper.Process.Pid
		testInstance(base).Thaw()
		if err := waitFor(10*time.Second, func() (bool, error) {
			stopped, err := threadsStopped(pid)
			return !stopped, err
		}); err != nil {
			t.Fatalf("Thaw left the Relay stopped: %v", err)
		}
		requireNoFreezeMark(t, base)
	})

	t.Run("ThawFromRecord", func(t *testing.T) {
		_, base := setup(t)
		helper := markAndStop(t, base)
		pid := helper.Process.Pid
		testInstance(base).ThawFromRecord()
		if err := waitFor(10*time.Second, func() (bool, error) {
			stopped, err := threadsStopped(pid)
			return !stopped, err
		}); err != nil {
			t.Fatalf("ThawFromRecord left the Relay stopped: %v", err)
		}
		requireNoFreezeMark(t, base)
	})
}

// A freeze mark that names the Relay's process id but another start time is
// not this Relay's mark and must not make a send act on it.
func TestFreezeMarkWithAnotherStartCountsForNothing(t *testing.T) {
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
	other := start + "-earlier"
	if err := os.WriteFile(freezeMarkPath(base), []byte(strconv.Itoa(pid)+" "+other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if freezeMarked(base, pid, start) {
		t.Error("a freeze mark with another start counted for this Relay")
	}
	checks, _ := countIdentification(t)
	testInstance(base).ThawFromRecord()
	if checks() != 0 {
		t.Errorf("ThawFromRecord acted on a freeze mark with another start: identified the Relay %d times", checks())
	}
}

// While a command pauses before taking the freeze lock, a setup may finish and
// record another Relay. It must act on the record it reads under the lock, not
// on the one it read before.
func TestThawFromRecordLooksAgainUnderTheFreezeLock(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	newStart := store.ProcessStartID(os.Getpid())
	if newStart == "" {
		t.Skip("this system does not identify a process start")
	}
	unlock, err := lockFreeze(filepath.Dir(base))
	if err != nil || unlock == nil {
		t.Fatalf("lockFreeze held = %t, err %v; want held", unlock != nil, err)
	}
	released := false
	release := func() {
		if !released {
			unlock()
			released = true
		}
	}
	t.Cleanup(release)
	mark := freezeMarkPath(base)
	if err := syscall.Mkfifo(mark, 0o600); err != nil {
		t.Fatal(err)
	}
	helper := startRelayHelper(t, base+".lock")
	oldPID := helper.Process.Pid
	oldStart := store.ProcessStartID(oldPID)
	if oldStart == "" {
		t.Skip("this system does not identify a process start")
	}
	checks, _ := countIdentification(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		testInstance(base).ThawFromRecord()
	}()
	writerCh := make(chan *os.File, 1)
	writerErr := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(mark, os.O_WRONLY, 0)
		if err != nil {
			writerErr <- err
			return
		}
		writerCh <- f
	}()
	var writer *os.File
	select {
	case writer = <-writerCh:
	case err := <-writerErr:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("the send never reached the freeze mark")
	}
	// The send has read the old record and is waiting on the mark. Finish the
	// setup: stop the old Relay, record a new one and release the freeze lock.
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	if err := os.WriteFile(base+".lock", []byte(strconv.Itoa(os.Getpid())+" "+newStart+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := writer.WriteString(strconv.Itoa(oldPID) + " " + oldStart + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the send did not return")
	}
	if checks() != 0 {
		t.Errorf("the send acted on the record it read before the freeze lock: identified the Relay %d times", checks())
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
		thaw, err := freeze(pid, freezeWait)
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
