// Package lifecycle stops, wakes and replaces a running background process of
// an installation: its instance lock, the record of its process id and start
// time, the freeze mark and the freeze lock, and the process that holds it.
package lifecycle

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

const (
	// defaultStopWait is how long Stop and the waits around it take before
	// giving up; a wait limit of zero means this default.
	defaultStopWait = 30 * time.Second
	startWait       = 10 * time.Second
	identifyWait    = time.Second
	freezeWait      = time.Second
	replacePoll     = 5 * time.Millisecond
)

// Instance is a background process an owner launches and replaces. The owner
// tells it the lock file, the arguments after the executable name that
// identify the process, how to start it, whether it is busy and how long to
// wait.
type Instance struct {
	LockPath string
	Args     []string
	Start    func() error
	// Busy reports whether the process must not be stopped now: checked before
	// it is paused and again while it is paused.
	Busy         func(pid int, frozen bool) (bool, error)
	StopWait     time.Duration
	StartWait    time.Duration
	IdentifyWait time.Duration
	FreezeWait   time.Duration
}

func (i Instance) stopWait() time.Duration {
	if i.StopWait > 0 {
		return i.StopWait
	}
	return defaultStopWait
}

func (i Instance) startWait() time.Duration {
	if i.StartWait > 0 {
		return i.StartWait
	}
	return startWait
}

func (i Instance) identifyWait() time.Duration {
	if i.IdentifyWait > 0 {
		return i.IdentifyWait
	}
	return identifyWait
}

func (i Instance) freezeWait() time.Duration {
	if i.FreezeWait > 0 {
		return i.FreezeWait
	}
	return freezeWait
}

// base is the state name the lock file and freeze mark are named after.
func (i Instance) base() string {
	return strings.TrimSuffix(i.LockPath, ".lock")
}

// TryLock takes the instance lock at path if it is free. It returns neither a
// lock nor an error if another process holds it.
func TryLock(path string) (*os.File, error) {
	lock, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return lock, err
}

// Lock takes the instance lock at path, failing if another process holds it.
func Lock(path string) (*os.File, error) {
	return store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
}

// LockHeld reports whether the instance lock at lockPath is held.
func LockHeld(lockPath string) (bool, error) {
	f, err := TryLock(lockPath)
	if f == nil {
		return err == nil, err
	}
	store.Unlock(f)
	return false, nil
}

// WriteRecord names this process in the instance lock it holds.
func WriteRecord(lock *os.File) error {
	if err := lock.Truncate(0); err != nil {
		return err
	}
	pid := os.Getpid()
	_, err := lock.WriteAt(fmt.Appendf(nil, "%d %s\n", pid, store.ProcessStartID(pid)), 0)
	return err
}

// ReadRecord returns the PID and process start recorded in lockPath, or zero
// values. The start is empty on a system that cannot tell it.
func ReadRecord(lockPath string) (pid int, start string) {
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

var (
	errTimeout = errors.New("timed out")
	// ErrBusy is what Stop returns when the process stayed busy until StopWait.
	ErrBusy = errors.New("the process stayed busy")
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
