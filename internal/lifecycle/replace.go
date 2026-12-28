package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/store"
)

// Ending is what became of a process that was to be stopped.
type Ending int

const (
	EndingRunning    Ending = iota // not ended yet: look again
	EndingKilled                   // Stop killed it
	EndingExited                   // it ended by itself
	EndingSuperseded               // another process has taken its place
)

// Stop kills process pid while it is not busy, unless it ends without that.
func (i Instance) Stop(pid int) (end Ending, err error) {
	err = waitFor(i.stopWait(), func() (bool, error) {
		end, err = i.killIfIdle(pid)
		return end != EndingRunning, err
	})
	if errors.Is(err, errTimeout) {
		err = ErrBusy
		if !i.check(pid) {
			err = errUnidentified
		}
	}
	return end, err
}

// killIfIdle kills the process unless that would lose its work.
func (i Instance) killIfIdle(pid int) (Ending, error) {
	lockPath := i.LockPath
	if !i.check(pid) {
		held, err := LockHeld(lockPath)
		switch {
		case err != nil:
			return EndingRunning, err
		case !held:
			return EndingExited, nil
		case i.successor(pid):
			return EndingSuperseded, nil
		}
		return EndingRunning, nil
	}
	if busy, err := i.busy(pid, false); busy || err != nil {
		return EndingRunning, err
	}
	if !i.check(pid) {
		return EndingRunning, nil
	}
	return i.freezeAndKill(pid)
}

func (i Instance) busy(pid int, frozen bool) (bool, error) {
	if i.Busy == nil {
		return false, nil
	}
	return i.Busy(pid, frozen)
}

// successor reports whether a process other than pid holds the instance lock.
func (i Instance) successor(pid int) bool {
	other, err := i.findProcess()
	return err == nil && other != pid
}

// freezeMarkPath names the file in which an owner records the process it is
// about to freeze. An owner killed while freezing leaves it, so the next
// command can thaw the process even if the stop was still pending in some
// threads.
func freezeMarkPath(base string) string { return base + ".freeze" }

// markFreeze records pid as the process about to be frozen. It is written
// before SIGSTOP, so a remaining mark proves a stop may still be pending.
func markFreeze(base string, pid int) error {
	return os.WriteFile(freezeMarkPath(base), fmt.Appendf(nil, "%d %s\n", pid, store.ProcessStartID(pid)), 0o600)
}

// freezeMarked reports whether the freeze mark names process pid with start.
func freezeMarked(base string, pid int, start string) bool {
	markedPID, markedStart := ReadRecord(freezeMarkPath(base))
	return start != "" && markedPID == pid && markedStart == start
}

// Thaw resumes a process that an owner killed without thawing it left stopped,
// unless a living owner holds its freeze lock. It signals only a process the
// instance identifies as its own.
func (i Instance) Thaw() {
	base := i.base()
	unlock, _ := lockFreeze(filepath.Dir(base))
	if unlock == nil {
		return
	}
	defer unlock()
	lockPath := i.LockPath
	held, err := LockHeld(lockPath)
	if err != nil || !held {
		_ = os.Remove(freezeMarkPath(base))
		return
	}
	pid, err := i.findProcess()
	if err != nil || pid <= 0 {
		_ = os.Remove(freezeMarkPath(base))
		return
	}
	marked := freezeMarked(base, pid, store.ProcessStartID(pid))
	if !marked {
		stopped, err := threadsStopped(pid)
		if err != nil || !stopped {
			return
		}
	}
	_ = os.Remove(freezeMarkPath(base))
	i.resume(pid)
}

// resume resumes a verified stopped process and waits until none of it is
// still stopped.
func (i Instance) resume(pid int) {
	if !i.check(pid) {
		return
	}
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		return
	}
	_ = waitFor(i.freezeWait(), func() (bool, error) {
		stopped, err := threadsStopped(pid)
		return !stopped, err
	})
}

// ThawFromRecord resumes a stopped process named by the lock's record without
// searching for it, so a command beside a running process identifies nothing.
// A process without a usable record is left to Thaw. A living owner holding
// the freeze lock keeps its process stopped.
func (i Instance) ThawFromRecord() {
	base := i.base()
	lockPath := i.LockPath
	pid, start := ReadRecord(lockPath)
	if pid <= 1 || start == "" || store.ProcessStartID(pid) != start {
		return
	}
	marked := freezeMarked(base, pid, start)
	if !marked {
		stopped, err := threadsStopped(pid)
		if err != nil || !stopped {
			return
		}
	}
	unlock, _ := lockFreeze(filepath.Dir(base))
	if unlock == nil {
		return
	}
	defer unlock()
	// Look again under the freeze lock: an owner may have finished meanwhile.
	pid, start = ReadRecord(lockPath)
	if pid <= 1 || start == "" || store.ProcessStartID(pid) != start {
		return
	}
	marked = freezeMarked(base, pid, start)
	if !marked {
		stopped, err := threadsStopped(pid)
		if err != nil || !stopped {
			return
		}
	}
	_ = os.Remove(freezeMarkPath(base))
	i.resume(pid)
}

// freezeAndKill freezes the process, so that what it is seen doing is what it
// dies doing, and kills it unless it is busy.
func (i Instance) freezeAndKill(pid int) (Ending, error) {
	base := i.base()
	// Ending while the process is frozen would leave it so.
	release := deferInterrupts()
	defer release()
	unlock, err := lockFreeze(filepath.Dir(base))
	if unlock == nil {
		return EndingRunning, err
	}
	defer unlock()
	if err := markFreeze(base, pid); err != nil {
		return EndingRunning, err
	}
	defer func() { _ = os.Remove(freezeMarkPath(base)) }()
	thaw, err := freezeProcess(pid, i.freezeWait())
	dead := false
	defer func() {
		if !dead {
			thaw()
		}
	}()
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, errTimeout) {
		return EndingRunning, nil // thawed, to look again
	} else if err != nil {
		return EndingRunning, fmt.Errorf("stop process %d: %w", pid, err)
	}
	// Every thread has stopped, and no other owner can thaw it, so it can no
	// longer change: what it is now is what the kill reaches.
	if !i.check(pid) {
		return EndingRunning, nil
	}
	if busy, err := i.busy(pid, true); busy || err != nil {
		return EndingRunning, err
	}
	// A detached process leads its own session: kill the whole group, so that
	// the transport reading the outbox goes with it.
	target := pid
	if sid, err := unix.Getsid(pid); err == nil && sid == pid {
		target = -pid
	}
	if err := syscall.Kill(target, syscall.SIGKILL); err != nil {
		return EndingRunning, fmt.Errorf("kill process %d: %w", pid, err)
	}
	dead = true
	return EndingKilled, nil
}

// lockFreeze keeps other owners from freezing a process recorded in dir until
// unlock: the SIGCONT of one could thaw it between another's check and kill. It
// does not wait: a nil unlock and a nil error mean another owner has hold. The
// kernel lets go should this process die, which is also how a dead owner is
// told from a living one.
func lockFreeze(dir string) (unlock func(), err error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, fmt.Errorf("lock %s: %w", dir, err)
	}
	return func() { _ = f.Close() }, nil
}

// freezeProcess is freeze, replaced by a test that makes it time out once.
var freezeProcess = freeze

// freeze stops process pid and returns once none of it can run: kill returns
// while threads are still running. thaw lets it go on, and is never nil. The
// error is errTimeout if it has not stopped within wait.
func freeze(pid int, wait time.Duration) (thaw func(), err error) {
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		return func() {}, err
	}
	thaw = func() { _ = syscall.Kill(pid, syscall.SIGCONT) }
	return thaw, waitFor(wait, func() (bool, error) { return threadsStopped(pid) })
}

// deferInterrupts holds back SIGINT, SIGTERM, SIGHUP, SIGQUIT and SIGTSTP until
// the returned function is called, which then raises one that arrived meanwhile.
func deferInterrupts() (release func()) {
	var deferred []os.Signal
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTSTP} {
		if !signal.Ignored(sig) {
			deferred = append(deferred, sig)
		}
	}
	// Notify with no signals would take every one.
	if len(deferred) == 0 {
		return func() {}
	}
	arrived := make(chan os.Signal, 1)
	signal.Notify(arrived, deferred...)
	return func() {
		signal.Stop(arrived)
		select {
		case sig := <-arrived:
			_ = syscall.Kill(os.Getpid(), sig.(syscall.Signal))
			time.Sleep(time.Second) // it ends this process first
		default:
		}
	}
}

// Identify returns the process holding the instance lock, or 0 if none does.
// It retries for a moment: a command probing the lock holds it too.
func (i Instance) Identify() (pid int, err error) {
	err = waitFor(i.identifyWait(), func() (bool, error) {
		held, err := LockHeld(i.LockPath)
		if !held || err != nil {
			return true, err
		}
		pid, err = i.findProcess()
		if errors.Is(err, errUnidentified) {
			return false, nil
		}
		return true, err
	})
	if errors.Is(err, errTimeout) {
		err = errUnidentified
	}
	return pid, err
}

var errUnidentified = errors.New("which process it is cannot be told for certain")

// findProcess asks the process the instance recorded, and failing that, for a
// process that recorded none, looks among the processes that have the lock
// file open.
func (i Instance) findProcess() (int, error) {
	if pid, start := ReadRecord(i.LockPath); start != "" && store.ProcessStartID(pid) == start && i.check(pid) {
		return pid, nil
	}
	pids, err := listLockOpeners(i.LockPath)
	if err != nil {
		return 0, fmt.Errorf("list processes: %w", err)
	}
	pids = slices.DeleteFunc(pids, func(pid int) bool { return !i.check(pid) })
	if len(pids) != 1 {
		return 0, errUnidentified
	}
	return pids[0], nil
}

// checkProcess and listLockOpeners are isProcess and lockOpeners, replaced by
// tests that count how a process is identified.
var (
	checkProcess    = func(i Instance, pid int) bool { return i.isProcess(pid) }
	listLockOpeners = lockOpeners
)

func (i Instance) check(pid int) bool { return checkProcess(i, pid) }

// isProcess reports whether process pid is this user's process for this
// instance holding its lock file.
func (i Instance) isProcess(pid int) bool {
	if pid <= 1 || pid == os.Getpid() {
		return false
	}
	if uid, ok := ProcessUID(pid); !ok || uid != os.Getuid() {
		return false
	}
	args, ok := ProcessArgs(pid)
	return ok && len(args) == len(i.Args)+1 && slices.Equal(args[1:], i.Args) && HoldsLock(pid, i.LockPath)
}

// End stops every process that takes the instance lock, and returns that lock
// held, so that none runs until it is let go.
func (i Instance) End() (lock *os.File, err error) {
	lockPath := i.LockPath
	err = waitFor(i.stopWait(), func() (bool, error) {
		if lock, err = TryLock(lockPath); lock != nil || err != nil {
			return true, err
		}
		pid, err := i.Identify()
		if pid == 0 || err != nil {
			return false, err
		}
		_, err = i.Stop(pid)
		return false, err
	})
	return lock, err
}

// StartAfter starts the process once the stopped one, pid, has let go of the
// instance lock, and waits for the new one to record itself. It starts none if
// another process takes over first.
func (i Instance) StartAfter(pid int) error {
	var lock *os.File
	err := waitFor(i.stopWait(), func() (bool, error) {
		f, err := TryLock(i.LockPath)
		if f == nil && err == nil {
			return i.successor(pid), nil
		}
		lock = f
		return err == nil, err
	})
	if err != nil {
		return fmt.Errorf("instance lock: %w", err)
	}
	if lock == nil {
		return nil
	}
	// Drop the old record, so that the next one is the new process's.
	err = lock.Truncate(0)
	store.Unlock(lock)
	if err != nil {
		return err
	}
	if err := i.Start(); err != nil {
		return err
	}
	return waitFor(i.startWait(), func() (bool, error) {
		pid, _ := ReadRecord(i.LockPath)
		return pid > 0, nil
	})
}
