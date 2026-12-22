package main

import (
	"bytes"
	"errors"
	"os"
	osExec "os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/store"
)

// stopped reports whether process pid is stopped, as by SIGSTOP.
func stopped(t *testing.T, pid int) bool {
	t.Helper()
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	// The state follows the command, which is in parentheses.
	return bytes.HasPrefix(data[bytes.LastIndexByte(data, ')')+1:], []byte(" T "))
}

// stopWhileFrozen stops setup at a moment when it has the Relay relay frozen.
func stopWhileFrozen(t *testing.T, setup, relay int) {
	t.Helper()
	deadline := time.Now().Add(replaceWait)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(setup, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		var status unix.WaitStatus
		if _, err := unix.Wait4(setup, &status, unix.WUNTRACED, nil); err != nil || !status.Stopped() {
			t.Fatalf("setup ended early: %v, status %v", err, status)
		}
		if stopped(t, relay) {
			return
		}
		if err := syscall.Kill(setup, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("setup was never seen with the relay frozen")
}

// deliveryLock takes agent's delivery lock, to hand to a Relay that setup must
// then keep looking at: unlike a push, it does not time out.
func (b *switchbed) deliveryLock(agent string) *os.File {
	b.t.Helper()
	release, err := b.local.LockDelivery(agent)
	if err != nil {
		b.t.Fatal(err)
	}
	release() // the mailbox exists now
	lock, err := store.LockFile(filepath.Join(b.state, "mail", agent, "delivery.lock"), os.O_RDWR, syscall.LOCK_EX)
	if err != nil {
		b.t.Fatal(err)
	}
	return lock
}

// An interrupt that arrives while setup has a Relay frozen must not leave it so.
func TestSetupInterruptedLeavesNoRelayStopped(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skip("ignored here, so by setup too")
			}
			b := newSwitchbed(t)
			b.enroll(store.Agent{ID: "manager"})
			held := b.deliveryLock("manager")
			old := b.startRelay(b.oldBin, held)
			_ = held.Close() // the Relay keeps the lock
			b.stopSetupRelays()

			setup := osExec.Command(b.newBin, "skill", "setup")
			setup.Env = b.env
			if err := setup.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = setup.Process.Kill() })
			stopWhileFrozen(t, setup.Process.Pid, old.Process.Pid)
			for _, send := range []syscall.Signal{sig, syscall.SIGCONT} {
				if err := syscall.Kill(setup.Process.Pid, send); err != nil {
					t.Fatal(err)
				}
			}

			var exit *osExec.ExitError
			if err := setup.Wait(); !errors.As(err, &exit) {
				t.Errorf("setup ended with %v, want it interrupted", err)
			} else if status := exit.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != sig {
				t.Errorf("setup ended with %v, want it ended by %v", exit, sig)
			}
			if stopped(t, old.Process.Pid) {
				t.Error("the relay was left stopped")
			}
			if relayLockFree(b.lockPath()) {
				t.Error("the relay is gone")
			}
		})
	}
}
