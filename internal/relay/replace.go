package relay

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

const (
	// defaultStopWait is how long Replace waits to find a Relay outside a
	// delivery, and then for its instance lock.
	defaultStopWait = 30 * time.Second
	startWait       = 10 * time.Second
	identifyWait    = time.Second
	freezeWait      = time.Second
	replacePoll     = 5 * time.Millisecond
)

// Replacement is what replacing one Machine's running Relay came to.
type Replacement struct {
	Machine string
	Err     error // why it was not replaced and what to do, or nil
}

// Replace stops every Relay running in this state directory and starts one from
// this binary in its place. A Machine with no running Relay gets none.
//
// A Relay is stopped only when its process is identified for certain, and only
// while it is not in the middle of a delivery: a push cut short is not repeated
// when the next Relay reads the message again. Deliveries by other processes do
// not delay it.
func (r Relay) Replace() ([]Replacement, error) {
	entries, err := os.ReadDir(filepath.Join(r.Delivery.Store.Root(), "relay"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var done []Replacement
	for _, entry := range entries {
		machine, ok := strings.CutSuffix(entry.Name(), ".lock")
		if !ok {
			continue
		}
		replaced, err := r.replace(machine)
		if replaced || err != nil {
			done = append(done, Replacement{Machine: machine, Err: err})
		}
	}
	return done, nil
}

func (r Relay) replace(machine string) (bool, error) {
	base, err := paths(r.Delivery.Store.Root(), machine)
	if err != nil {
		return false, err
	}
	r.thawRelay(machine, base)
	lockPath := base + ".lock"
	stillOld := func(cause error) error {
		return fmt.Errorf("the %s relay still runs the old binary: %w. To stop it, kill the process that holds %s (lsof shows it)", machine, cause, lockPath)
	}
	// stillStartable is stillOld for a Machine that a send can still start a Relay of.
	stillStartable := func(cause error) error {
		return fmt.Errorf("%w; the next send then starts a new one", stillOld(cause))
	}
	pid, err := identify(machine, lockPath)
	if err != nil {
		return false, stillStartable(err)
	}
	if pid == 0 {
		return false, nil
	}
	// Never stop what cannot be started again.
	if err := (remote.Client{Machines: r.Delivery.Machines}).Validate(machine); err != nil {
		return false, stillOld(fmt.Errorf("a new one could not start: %w", err))
	}
	end, err := r.stop(machine, base, pid)
	if errors.Is(err, errDelivering) {
		err = fmt.Errorf("%w; rerun recado skill setup once it ends", err)
	}
	if err != nil {
		return false, stillStartable(err)
	}
	switch end {
	case exited:
		return false, nil
	case superseded:
		return true, nil
	}
	if err := r.startAfter(machine, lockPath, pid); err != nil {
		return false, fmt.Errorf("the %s relay was stopped but a new one did not start: %w. The next send starts one; see %s.log", machine, err, base)
	}
	return true, nil
}

// Forget ends the running Relay of a removed Machine, if it has one, stopping it
// as Replace does, and deletes the cursor and outbox id it saved. It starts a
// Relay only if the Machine has been added again by then.
func (r Relay) Forget(machine string) error {
	base, err := paths(r.Delivery.Store.Root(), machine)
	if err != nil {
		return Unreachable(machine, err)
	}
	lockPath := base + ".lock"
	cursor, id := base+".cursor", base+".outbox-id"
	lock, err := r.endRelay(machine, base)
	if err != nil {
		// A Relay that still runs could write them back: leave them.
		return fmt.Errorf("its relay could not be ended: %w. Stop the process that holds %s (lsof shows it), then delete %s and %s", err, lockPath, cursor, id)
	}
	err = removeSaved(cursor, id)
	store.Unlock(lock)
	if err != nil {
		return fmt.Errorf("its saved cursor could not be deleted: %w. Delete %s and %s", err, cursor, id)
	}
	// Adding the Machine while the lock was held started no Relay.
	if err := r.startIfListed(machine); err != nil {
		return fmt.Errorf("it was added again meanwhile and its relay did not start: %w. The next send starts one", err)
	}
	return nil
}

// Unreachable is what Forget returns, and what its caller reports without a
// Relay to ask, when what a removed Machine's Relay saved cannot be looked at.
func Unreachable(machine string, err error) error {
	file := "relay/" + machine
	return fmt.Errorf("its relay state could not be reached: %w. Make the state directory usable, then stop the process that holds %s.lock in it, if any (lsof shows it), and delete %s.cursor and %s.outbox-id there", err, file, file, file)
}

// removeFile is replaced by a test that looks at the lock during a removal.
var removeFile = os.Remove

// removeSaved deletes what a Relay saved of its place in the outbox. The cursor
// goes first: an outbox id without one skips nothing.
func removeSaved(cursor, id string) error {
	for _, path := range []string{cursor, id} {
		if err := removeFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (r Relay) startIfListed(machine string) error {
	if r.Delivery.Machines == nil {
		return nil
	}
	machines, err := r.Delivery.Machines.List()
	if err != nil {
		return err
	}
	for _, m := range machines {
		if m.Name == machine {
			return r.startRelay(machine)
		}
	}
	return nil
}

// endRelay stops every Relay that takes machine's instance lock, and returns
// that lock held, so that none runs until it is let go.
func (r Relay) endRelay(machine, base string) (lock *os.File, err error) {
	lockPath := base + ".lock"
	err = waitFor(r.stopWait(), func() (bool, error) {
		if lock, err = tryInstanceLock(lockPath); lock != nil || err != nil {
			return true, err
		}
		pid, err := identify(machine, lockPath)
		if pid == 0 || err != nil {
			return false, err
		}
		_, err = r.stop(machine, base, pid)
		return false, err
	})
	return lock, err
}

// startAfter starts a Relay once the stopped one, pid, has let go of the
// instance lock, and waits for the new one to record itself. It starts none if
// another Relay takes over first.
func (r Relay) startAfter(machine, lockPath string, pid int) error {
	var lock *os.File
	err := waitFor(r.stopWait(), func() (bool, error) {
		f, err := tryInstanceLock(lockPath)
		if f == nil && err == nil {
			return successor(machine, lockPath, pid), nil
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
	// Drop the old record, so that the next one is the new Relay's.
	err = lock.Truncate(0)
	store.Unlock(lock)
	if err != nil {
		return err
	}
	if err := r.startRelay(machine); err != nil {
		return err
	}
	return waitFor(startWait, func() (bool, error) {
		pid, _ := readRecord(lockPath)
		return pid > 0, nil
	})
}

func (r Relay) stopWait() time.Duration {
	if r.StopWait > 0 {
		return r.StopWait
	}
	return defaultStopWait
}

var (
	errTimeout    = errors.New("timed out")
	errDelivering = errors.New("a delivery stayed in progress")
)

func waitFor(limit time.Duration, done func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := done()
		if ok || err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return errTimeout
		}
		time.Sleep(replacePoll)
	}
}

// ending is what became of a Relay process that was to be stopped.
type ending int

const (
	running    ending = iota // not ended yet: look again
	killed                   // stop killed it
	exited                   // it ended by itself
	superseded               // another Relay has taken its place
)

// stop kills the Relay process pid while it is not in the middle of a delivery,
// unless it ends without that.
func (r Relay) stop(machine, base string, pid int) (end ending, err error) {
	err = waitFor(r.stopWait(), func() (bool, error) {
		end, err = r.killIfIdle(machine, base, pid)
		return end != running, err
	})
	if errors.Is(err, errTimeout) {
		err = errDelivering
		if !checkRelay(pid, machine, base+".lock") {
			err = errUnidentified
		}
	}
	return end, err
}

// killIfIdle kills the Relay unless that would lose a message.
func (r Relay) killIfIdle(machine, base string, pid int) (ending, error) {
	lockPath := base + ".lock"
	if !checkRelay(pid, machine, lockPath) {
		held, err := lockHeld(lockPath)
		switch {
		case err != nil:
			return running, err
		case !held:
			return exited, nil
		case successor(machine, lockPath, pid):
			return superseded, nil
		}
		return running, nil
	}
	// A notice takes as long as the other machine does: do not freeze for it.
	if sending, err := r.noticeInFlight(base); sending || err != nil {
		return running, err
	}
	if !checkRelay(pid, machine, lockPath) {
		return running, nil
	}
	return r.freezeAndKill(machine, base, pid)
}

// successor reports whether a Relay other than process pid holds lockPath.
func successor(machine, lockPath string, pid int) bool {
	other, err := findRelay(machine, lockPath)
	return err == nil && other != pid
}

// freezeMarkPath names the file in which a setup records the Relay it is about
// to freeze. A setup killed while freezing leaves it, so the next command can
// thaw the Relay even if the stop was still pending in some threads.
func freezeMarkPath(base string) string { return base + ".freeze" }

// markFreeze records pid as the Relay about to be frozen. It is written before
// SIGSTOP, so a remaining mark proves a stop may still be pending.
func markFreeze(base string, pid int) error {
	return os.WriteFile(freezeMarkPath(base), fmt.Appendf(nil, "%d %s\n", pid, store.ProcessStartID(pid)), 0o600)
}

// freezeMarked reports whether the freeze mark names process pid with start.
func freezeMarked(base string, pid int, start string) bool {
	markedPID, markedStart := readRecord(freezeMarkPath(base))
	return start != "" && markedPID == pid && markedStart == start
}

// thawRelay resumes a Relay that a setup killed without thawing it left
// stopped, unless a living setup holds its freeze lock. It signals only a
// process isRelay identifies as this Machine's Relay.
func (r Relay) thawRelay(machine, base string) {
	unlock, _ := lockFreeze(filepath.Dir(base))
	if unlock == nil {
		return
	}
	defer unlock()
	lockPath := base + ".lock"
	held, err := lockHeld(lockPath)
	if err != nil || !held {
		_ = os.Remove(freezeMarkPath(base))
		return
	}
	pid, err := findRelay(machine, lockPath)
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
	resumeRelay(machine, lockPath, pid)
}

// resumeRelay resumes a verified stopped Relay and waits until none of it is
// still stopped.
func resumeRelay(machine, lockPath string, pid int) {
	if !checkRelay(pid, machine, lockPath) {
		return
	}
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		return
	}
	_ = waitFor(freezeWait, func() (bool, error) {
		stopped, err := threadsStopped(pid)
		return !stopped, err
	})
}

// thawRelayForEnroll resumes a stopped Relay named by the lock's record without
// searching for it, so a send beside a running Relay identifies nothing. A
// Relay without a usable record is left to Replace. A living setup holding the
// freeze lock keeps its Relay stopped.
func (r Relay) thawRelayForEnroll(machine, base string) {
	lockPath := base + ".lock"
	pid, start := readRecord(lockPath)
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
	// Look again under the freeze lock: a setup may have finished meanwhile.
	pid, start = readRecord(lockPath)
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
	resumeRelay(machine, lockPath, pid)
}

// freezeAndKill freezes the Relay, so that what it is seen doing is what it dies
// doing, and kills it unless it is busy.
func (r Relay) freezeAndKill(machine, base string, pid int) (ending, error) {
	lockPath := base + ".lock"
	// Ending while the Relay is frozen would leave it so.
	release := deferInterrupts()
	defer release()
	unlock, err := lockFreeze(filepath.Dir(base))
	if unlock == nil {
		return running, err
	}
	defer unlock()
	if err := markFreeze(base, pid); err != nil {
		return running, err
	}
	defer func() { _ = os.Remove(freezeMarkPath(base)) }()
	thaw, err := freezeProcess(pid)
	dead := false
	defer func() {
		if !dead {
			thaw()
		}
	}()
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, errTimeout) {
		return running, nil // thawed, to look again
	} else if err != nil {
		return running, fmt.Errorf("stop process %d: %w", pid, err)
	}
	// Every thread has stopped, and no other setup can thaw it, so it can no
	// longer change: what it is now is what the kill reaches.
	if !checkRelay(pid, machine, lockPath) {
		return running, nil
	}
	busy, err := r.delivering(pid)
	if busy || err != nil {
		return running, err
	}
	// The Relay may have started a notice before it froze.
	sending, err := r.noticeInFlight(base)
	if sending || err != nil {
		return running, err
	}
	// A detached Relay leads its own session: kill the whole group, so that the
	// transport reading the outbox goes with it.
	target := pid
	if sid, err := unix.Getsid(pid); err == nil && sid == pid {
		target = -pid
	}
	if err := syscall.Kill(target, syscall.SIGKILL); err != nil {
		return running, fmt.Errorf("kill process %d: %w", pid, err)
	}
	dead = true
	return killed, nil
}

// lockFreeze keeps other setups from freezing a Relay recorded in dir until
// unlock: the SIGCONT of one could thaw it between another's check and kill. It
// does not wait: a nil unlock and a nil error mean another setup has hold. The
// kernel lets go should this process die, which is also how a dead setup is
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
// error is errTimeout if it has not stopped within freezeWait.
func freeze(pid int) (thaw func(), err error) {
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		return func() {}, err
	}
	thaw = func() { _ = syscall.Kill(pid, syscall.SIGCONT) }
	return thaw, waitFor(freezeWait, func() (bool, error) { return threadsStopped(pid) })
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

// delivering reports whether process pid holds a delivery lock: it is then in
// the middle of a delivery. A Relay only waiting for one has changed nothing
// that reading the message again would not repair.
func (r Relay) delivering(pid int) (bool, error) {
	mail := filepath.Join(r.Delivery.Store.Root(), "mail")
	entries, err := os.ReadDir(mail)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var locks []string
	for _, entry := range entries {
		if entry.IsDir() {
			locks = append(locks, filepath.Join(mail, entry.Name(), "delivery.lock"))
		}
	}
	return holdsAnyLock(pid, locks)
}

func lockHeld(lockPath string) (bool, error) {
	f, err := tryInstanceLock(lockPath)
	if f == nil {
		return err == nil, err
	}
	store.Unlock(f)
	return false, nil
}

// identify returns the process of the Relay holding lockPath, or 0 if none
// does. It retries for a moment: a send probing the lock holds it too.
func identify(machine, lockPath string) (pid int, err error) {
	err = waitFor(identifyWait, func() (bool, error) {
		held, err := lockHeld(lockPath)
		if !held || err != nil {
			return true, err
		}
		pid, err = findRelay(machine, lockPath)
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

// findRelay asks the process the Relay recorded, and failing that, for a Relay
// that recorded none, looks among the processes that have the lock file open.
func findRelay(machine, lockPath string) (int, error) {
	if pid, start := readRecord(lockPath); start != "" && store.ProcessStartID(pid) == start && checkRelay(pid, machine, lockPath) {
		return pid, nil
	}
	pids, err := listLockOpeners(lockPath)
	if err != nil {
		return 0, fmt.Errorf("list processes: %w", err)
	}
	pids = slices.DeleteFunc(pids, func(pid int) bool { return !checkRelay(pid, machine, lockPath) })
	if len(pids) != 1 {
		return 0, errUnidentified
	}
	return pids[0], nil
}

// checkRelay and listLockOpeners are isRelay and lockOpeners, replaced by tests
// that count how a Relay is identified.
var (
	checkRelay      = isRelay
	listLockOpeners = lockOpeners
)

// isRelay reports whether process pid is this user's `recado relay machine`
// holding lockPath.
func isRelay(pid int, machine, lockPath string) bool {
	if pid <= 1 || pid == os.Getpid() {
		return false
	}
	if uid, ok := processUID(pid); !ok || uid != os.Getuid() {
		return false
	}
	args, ok := processArgs(pid)
	return ok && len(args) == 3 && args[1] == "relay" && args[2] == machine && holdsLock(pid, lockPath)
}

// writeRecord names this process in the instance lock it holds, for Replace.
func writeRecord(lock *os.File) error {
	if err := lock.Truncate(0); err != nil {
		return err
	}
	pid := os.Getpid()
	_, err := lock.WriteAt(fmt.Appendf(nil, "%d %s\n", pid, store.ProcessStartID(pid)), 0)
	return err
}

// readRecord returns the PID and process start recorded in lockPath, or zero
// values. The start is empty on a system that cannot tell it.
func readRecord(lockPath string) (pid int, start string) {
	data, err := os.ReadFile(lockPath)
	if err != nil || !bytes.HasSuffix(data, []byte("\n")) {
		return 0, ""
	}
	first, start, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	pid, err = strconv.Atoi(first)
	if err != nil {
		return 0, ""
	}
	return pid, start
}
