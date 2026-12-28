package relay

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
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
	instance := r.instanceFor(machine, base)
	instance.Thaw()
	lockPath := base + ".lock"
	stillOld := func(cause error) error {
		return fmt.Errorf("the %s relay still runs the old binary: %w. To stop it, kill the process that holds %s (lsof shows it)", machine, cause, lockPath)
	}
	// stillStartable is stillOld for a Machine that a send can still start a Relay of.
	stillStartable := func(cause error) error {
		return fmt.Errorf("%w; the next send then starts a new one", stillOld(cause))
	}
	pid, err := instance.Identify()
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
	end, err := instance.Stop(pid)
	if errors.Is(err, lifecycle.ErrBusy) {
		err = errDelivering
	}
	if errors.Is(err, errDelivering) {
		err = fmt.Errorf("%w; rerun recado skill setup once it ends", err)
	}
	if err != nil {
		return false, stillStartable(err)
	}
	switch end {
	case lifecycle.EndingExited:
		return false, nil
	case lifecycle.EndingSuperseded:
		return true, nil
	}
	if err := instance.StartAfter(pid); err != nil {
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
	lock, err := r.instanceFor(machine, base).End()
	if errors.Is(err, lifecycle.ErrBusy) {
		err = errDelivering
	}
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

var errDelivering = errors.New("a delivery stayed in progress")

// instanceFor is the lifecycle instance of machine's Relay.
func (r Relay) instanceFor(machine, base string) lifecycle.Instance {
	return lifecycle.Instance{
		LockPath: base + ".lock",
		Args:     []string{"relay", machine},
		Start:    func() error { return r.startRelay(machine) },
		Busy: func(pid int, frozen bool) (bool, error) {
			if frozen {
				if busy, err := r.delivering(pid); busy || err != nil {
					return busy, err
				}
			}
			return r.noticeInFlight(base)
		},
		StopWait: r.StopWait,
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
	return lifecycle.HoldsAnyLock(pid, locks)
}

// tryInstanceLock takes the instance lock at path if it is free. It returns
// neither a lock nor an error if another process holds it.
func tryInstanceLock(path string) (*os.File, error) {
	return lifecycle.TryLock(path)
}

// lockHeld reports whether the instance lock at lockPath is held.
func lockHeld(lockPath string) (bool, error) {
	return lifecycle.LockHeld(lockPath)
}
