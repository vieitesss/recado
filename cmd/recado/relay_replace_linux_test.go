package main

import (
	"bytes"
	"errors"
	"os"
	osExec "os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

// processStopped reports whether process pid is stopped, as by SIGSTOP.
func processStopped(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	// The state follows the command, which is in parentheses.
	return err == nil && bytes.HasPrefix(data[bytes.LastIndexByte(data, ')')+1:], []byte(" T "))
}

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

// killWhileFrozen kills setup at a moment when it has the Relay relay frozen.
func killWhileFrozen(t *testing.T, setup *osExec.Cmd, relay int) {
	t.Helper()
	stopWhileFrozen(t, setup.Process.Pid, relay)
	if err := setup.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := setup.Wait(); err == nil {
		t.Fatal("setup ended without being killed")
	}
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

// freezeRelay stops the Relay, as a setup about to replace it does, at a moment
// when it does not hold the senders lock: one stopped while holding it would
// keep every Enroll waiting for as long as the test keeps it stopped.
func (b *switchbed) freezeRelay(pid int) {
	b.t.Helper()
	path := filepath.Join(b.state, "relay", "rpi.senders")
	for {
		lock, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			b.t.Fatal(err)
		}
		defer store.Unlock(lock)
		// The Relay replaces the file when it prunes it, so take the lock again
		// if this one is on the old file.
		locked, err := lock.Stat()
		if err != nil {
			b.t.Fatal(err)
		}
		if current, err := os.Stat(path); err == nil && os.SameFile(locked, current) {
			break
		}
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		b.t.Fatal(err)
	}
	b.waitFor("the relay to stop", func() bool { return processStopped(pid) })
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

// hasOpen reports whether process pid has the file at path open.
func hasOpen(pid int, path string) bool {
	want, err := os.Stat(path)
	if err != nil {
		return false
	}
	fds, err := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/fd/*")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(fds, func(fd string) bool {
		got, err := os.Stat(fd)
		return err == nil && os.SameFile(got, want)
	})
}

// A Relay killed while it only waits for a delivery lock someone else holds has
// claimed nothing: the next one pushes the reply, once.
func TestSetupKillsRelayWaitingToDeliver(t *testing.T) {
	b := newSwitchbed(t)
	pi := newSlowPi(t)
	b.enroll(store.Agent{ID: "manager", Harness: "pi", Endpoint: pi.socket})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	held := b.deliveryLock("manager")
	defer held.Close()
	b.reply("manager", "held up")
	b.waitFor("the relay to wait for the delivery lock", func() bool {
		return hasOpen(old.Process.Pid, held.Name())
	})

	out := b.run(b.newBin, "skill", "setup")

	if strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}
	b.replacedRelay(old.Process.Pid)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	b.waitFor("the new relay to push", func() bool { return pi.pushes("held up") > 0 })
	// The Relay takes replies in order, so a second push would come before this.
	b.reply("manager", "next")
	b.waitFor("the following reply", func() bool { return pi.pushes("next") > 0 })
	if n := pi.pushes("held up"); n != 1 {
		t.Errorf("pushed %d times, want once", n)
	}
}

// A part setup cannot install must not leave a Relay on the old binary.
func TestSetupThatFailsStillReplacesTheRelay(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	// A directory where the skill goes, so that setup cannot install it.
	skill := filepath.Join(filepath.Dir(b.state), "home", ".claude", "skills", "recado", "SKILL.md")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}

	setup := osExec.Command(b.newBin, "skill", "setup")
	setup.Env = b.env
	setup.WaitDelay = replaceWait
	out, err := setup.CombinedOutput()

	var exit *osExec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("setup ended with %v, want exit status 1:\n%s", err, out)
	}
	b.replacedRelay(old.Process.Pid)
}

// An interrupt that arrives while setup has a Relay frozen must not leave it so.
func TestSetupInterruptedLeavesNoRelayStopped(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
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
			err := setup.Wait()
			if !errors.As(err, &exit) {
				t.Errorf("setup ended with %v, want it interrupted", err)
			} else if sig == syscall.SIGQUIT {
				if exit.ExitCode() != 2 {
					t.Errorf("setup ended with %v, want the Go SIGQUIT exit status 2", exit)
				}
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

// SIGTSTP is held back like SIGINT until the Relay runs again, and then stops
// setup as it normally would.
func TestSetupDefersSIGTSTPUntilTheRelayContinues(t *testing.T) {
	if signal.Ignored(syscall.SIGTSTP) {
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
	if err := syscall.Kill(setup.Process.Pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(setup.Process.Pid, syscall.SIGTSTP); err != nil {
		t.Fatal(err)
	}

	b.waitFor("the relay to continue", func() bool { return !processStopped(old.Process.Pid) })
	if commandLine(old.Process.Pid) != b.oldBin+" relay rpi" || relayLockFree(b.lockPath()) {
		t.Error("the relay did not stay running")
	}
	_ = setup.Process.Kill()
	_ = setup.Wait()
}

// A Relay kept stopped by a setup killed with SIGKILL goes on at the next
// Enroll.
func TestEnrollThawsRelayLeftFrozenByAKilledSetup(t *testing.T) {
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
	killWhileFrozen(t, setup, old.Process.Pid)
	if !processStopped(old.Process.Pid) {
		t.Fatal("the relay was not left stopped")
	}

	r := relay.Relay{Delivery: &deliver.Service{Store: b.local}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	b.waitFor("the relay to go on", func() bool { return !processStopped(old.Process.Pid) })
	if commandLine(old.Process.Pid) != b.oldBin+" relay rpi" || relayLockFree(b.lockPath()) {
		t.Fatal("the relay did not stay running")
	}
}

// A Relay kept stopped by a setup killed with SIGKILL goes on at the next
// recado skill setup, even when that setup cannot replace it.
func TestSetupThawsRelayLeftFrozenByAKilledSetup(t *testing.T) {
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
	killWhileFrozen(t, setup, old.Process.Pid)
	if !processStopped(old.Process.Pid) {
		t.Fatal("the relay was not left stopped")
	}
	machines := machine.Registry{Path: filepath.Join(filepath.Dir(b.state), "config", "recado", "machines.toml"), Kinds: machine.DefaultKinds()}
	if err := machines.Remove("rpi"); err != nil {
		t.Fatal(err)
	}

	out := b.run(b.newBin, "skill", "setup")

	if !strings.Contains(out, "warning: the rpi relay still runs the old binary") {
		t.Errorf("setup output lacks its warning:\n%s", out)
	}
	if processStopped(old.Process.Pid) {
		t.Error("setup left the relay stopped")
	}
	if commandLine(old.Process.Pid) != b.oldBin+" relay rpi" || relayLockFree(b.lockPath()) {
		t.Error("the relay did not stay running")
	}
}

// A living setup's freeze lock keeps Enroll from thawing the Relay it holds.
func TestEnrollDoesNotThawRelayALivingSetupHolds(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	b.freezeRelay(old.Process.Pid)
	other, err := os.Open(filepath.Dir(b.lockPath()))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	r := relay.Relay{Delivery: &deliver.Service{Store: b.local}, Start: func(string) error { return nil }}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if !processStopped(old.Process.Pid) {
		t.Fatal("Enroll thawed a relay a living setup holds")
	}
	// A child another test just forked can hold the freeze lock through an
	// inherited duplicate of the descriptor until it execs. A duplicate models
	// that window, and retrying Enroll in the wait models the next real use.
	dup, err := syscall.Dup(int(other.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	if !processStopped(old.Process.Pid) {
		t.Fatal("Enroll thawed a relay while a duplicate of the freeze lock was open")
	}
	if err := syscall.Close(dup); err != nil {
		t.Fatal(err)
	}
	b.waitFor("the relay to go on", func() bool {
		if err := r.Enroll("rpi", "manager"); err != nil {
			t.Fatal(err)
		}
		return !processStopped(old.Process.Pid)
	})
}

// A living setup's freeze lock keeps another setup from thawing its Relay.
func TestSetupDoesNotThawRelayALivingSetupHolds(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	b.freezeRelay(old.Process.Pid)
	other, err := os.Open(filepath.Dir(b.lockPath()))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	setup := b.startSetup()
	time.Sleep(time.Second)
	if !processStopped(old.Process.Pid) {
		t.Fatal("setup thawed a relay a living setup holds")
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	out := setup()

	b.replacedRelay(old.Process.Pid)
	if !strings.Contains(out, "replaced") || strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}
}
