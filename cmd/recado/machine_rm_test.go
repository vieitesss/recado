package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// removedJSON is what `machine rm rpi --json` prints.
const removedJSON = "{\n  \"name\": \"rpi\"\n}\n"

// relayFile is the file of rpi's Relay state with the suffix.
func (b *switchbed) relayFile(suffix string) string {
	return strings.TrimSuffix(b.lockPath(), ".lock") + suffix
}

func (b *switchbed) exists(suffix string) bool {
	b.t.Helper()
	_, err := os.Stat(b.relayFile(suffix))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatal(err)
	}
	return err == nil
}

// deliverOne has a Relay deliver one reply, so that it has a cursor and an
// outbox id saved.
func (b *switchbed) deliverOne(body string) {
	b.t.Helper()
	b.reply("manager", body)
	b.waitFor("the reply and the cursor after it", func() bool {
		return slices.Contains(b.bodies("manager"), body) && b.exists(".cursor") && b.exists(".outbox-id")
	})
}

func TestMachineRmStartsTheNextRelayFromACleanCursor(t *testing.T) {
	for name, running := range map[string]bool{"with a relay running and connected": true, "without a relay": false} {
		t.Run(name, func(t *testing.T) {
			b := newSwitchbed(t)
			b.enroll(store.Agent{ID: "manager"})
			old := b.startRelay(b.oldBin)
			b.deliverOne("from-rpi")
			if !running {
				_ = syscall.Kill(-old.Process.Pid, syscall.SIGKILL)
				b.waitFor("the relay to end", func() bool { return relayLockFree(b.lockPath()) })
			}
			if err := os.WriteFile(b.relayFile(".undeliverable"), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			out := b.run(b.newBin, "machine", "rm", "rpi", "--json")

			if out != removedJSON {
				t.Errorf("rm output = %q", out)
			}
			if !relayLockFree(b.lockPath()) {
				t.Errorf("a relay is running: %q", commandLine(recordedPID(b.lockPath())))
			}
			b.waitFor("the old relay to be gone", func() bool { return commandLine(old.Process.Pid) != b.oldBin+" relay rpi" })
			for _, suffix := range []string{".cursor", ".outbox-id"} {
				if b.exists(suffix) {
					t.Errorf("rm left %s", b.relayFile(suffix))
				}
			}
			for _, suffix := range []string{".senders", ".log", ".undeliverable"} {
				if !b.exists(suffix) {
					t.Errorf("rm deleted %s", b.relayFile(suffix))
				}
			}

			b.replyFrom("other", "manager", "from-other-1")
			b.replyFrom("other", "manager", "from-other-2")
			b.stopSetupRelays()
			// Adding the machine again starts its Relay for the caller.
			b.run(b.newBin, "machine", "add", "rpi", "ssh", "other")
			b.waitFor("the other target's replies", func() bool { return len(b.bodies("manager")) >= 3 })
			got := b.bodies("manager")
			slices.Sort(got)
			if want := []string{"from-other-1", "from-other-2", "from-rpi"}; !slices.Equal(got, want) {
				t.Errorf("mailbox = %q, want %q", got, want)
			}
		})
	}
}

func TestMachineRmEndsTheRelayOnlyAfterItsDelivery(t *testing.T) {
	b := newSwitchbed(t)
	old, pi := b.relayMidPush()
	cmd := b.command(b.newBin, "machine", "rm", "rpi")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	b.waitFor("rm to look at the relay", func() bool { return wasFrozen(old.Process.Pid) })
	time.Sleep(100 * time.Millisecond)
	if commandLine(old.Process.Pid) != b.oldBin+" relay rpi" {
		t.Error("the relay was ended in the middle of a push")
	}
	close(pi.release)
	select {
	case err := <-done:
		if err != nil || out.Len() != 0 {
			t.Fatalf("rm: %v: %q", err, &out)
		}
	case <-time.After(2 * replaceWait):
		t.Fatal("rm did not end")
	}

	if !relayLockFree(b.lockPath()) || b.exists(".cursor") || b.exists(".outbox-id") {
		t.Error("rm left the relay, its cursor or its outbox id")
	}
	if n := pi.pushes("pushing"); n != 1 {
		t.Errorf("pushed %d times, want once", n)
	}
}

func TestMachineAddedAgainWhileRmWaitsKeepsARelay(t *testing.T) {
	b := newSwitchbed(t)
	old, pi := b.relayMidPush()
	rm := b.command(b.newBin, "machine", "rm", "rpi")
	var out bytes.Buffer
	rm.Stdout, rm.Stderr = &out, &out
	if err := rm.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- rm.Wait() }()
	t.Cleanup(func() { _ = rm.Process.Kill() })
	// Whatever rm starts is this test's to end.
	b.stopSetupRelays()

	b.waitFor("rm to look at the relay", func() bool { return wasFrozen(old.Process.Pid) })
	// The old relay holds the instance lock, so add starts none.
	b.run(b.newBin, "machine", "add", "rpi", "ssh", "rpi")
	close(pi.release)
	select {
	case err := <-done:
		if err != nil || out.Len() != 0 {
			t.Fatalf("rm: %v: %q", err, &out)
		}
	case <-time.After(2 * replaceWait):
		t.Fatal("rm did not end")
	}

	// Nothing is sent and no session starts: only a relay rm left behind can
	// deliver this.
	b.reply("manager", "later")
	b.waitFor("the reply", func() bool { return slices.Contains(b.bodies("manager"), "later") })
	if n := pi.pushes("pushing"); n != 1 {
		t.Errorf("pushed the earlier message %d times, want once", n)
	}
}

func TestMachineRmWarnsWhenTheStateDirectoryIsUnusable(t *testing.T) {
	// The path, under the state root, that is a file and should not be.
	for name, path := range map[string]string{"state directory": "", "relay directory": "relay"} {
		t.Run(name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			blocked := filepath.Join(a.Root, path)
			if err := os.MkdirAll(filepath.Dir(blocked), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := a.Machines.Add("rpi", "ssh", "rpi"); err != nil {
				t.Fatal(err)
			}
			root := newRootCmd(a)
			var stderr bytes.Buffer
			root.SetOut(io.Discard)
			root.SetErr(&stderr)
			root.SetArgs([]string{"machine", "rm", "rpi"})

			if err := root.Execute(); err != nil {
				t.Fatalf("rm failed: %v: %s", err, &stderr)
			}

			for _, want := range []string{
				"warning: the rpi machine was removed, but its relay state could not be reached",
				"Make the state directory usable, then stop the process that holds relay/rpi.lock in it",
				"delete relay/rpi.cursor and relay/rpi.outbox-id there",
			} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, &stderr)
				}
			}
		})
	}
}

func TestMachineRmWarnsWhenTheRelayCannotBeEnded(t *testing.T) {
	// remove runs `machine rm rpi` in process, to set a short limit.
	remove := func(t *testing.T, b *switchbed) {
		t.Helper()
		t.Setenv("HOME", t.TempDir())
		a, _ := newTestApp(t, false)
		a.Root = b.state
		a.Machines = &machine.Registry{Path: filepath.Join(filepath.Dir(b.state), "config", "recado", "machines.toml"), Kinds: machine.DefaultKinds()}
		a.stopWait = 500 * time.Millisecond
		root := newRootCmd(a)
		var stdout, stderr bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		root.SetArgs([]string{"machine", "rm", "rpi", "--json"})

		if err := root.Execute(); err != nil {
			t.Fatalf("rm failed: %v: %s", err, &stderr)
		}

		if got := stdout.String(); got != removedJSON {
			t.Errorf("stdout = %q", got)
		}
		for _, want := range []string{
			"warning: the rpi machine was removed, but its relay could not be ended",
			"Stop the process that holds " + b.lockPath(),
			"delete " + b.relayFile(".cursor") + " and " + b.relayFile(".outbox-id"),
		} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr lacks %q:\n%s", want, &stderr)
			}
		}
		if strings.Contains(stderr.String(), "skill setup") {
			t.Errorf("stderr says to rerun setup:\n%s", &stderr)
		}
		if list := mustExec(t, a, "", "machine", "ls"); strings.Contains(list, "rpi") {
			t.Errorf("rpi is still listed:\n%s", list)
		}
		// A Relay that still runs could write them back.
		if !b.exists(".cursor") || !b.exists(".outbox-id") {
			t.Error("rm deleted the cursor or the outbox id of a relay it did not end")
		}
	}
	for name, keep := range busy {
		t.Run(name, func(t *testing.T) {
			b := newSwitchbed(t)
			b.enroll(store.Agent{ID: "manager"})
			old := b.startRelay(b.oldBin)
			b.deliverOne("first")
			release := keep(b)

			remove(t, b)

			if got := commandLine(old.Process.Pid); got != b.oldBin+" relay rpi" {
				t.Fatalf("the relay runs %q", got)
			}
			release()
			// Left frozen, it would deliver nothing.
			b.reply("manager", "later")
			b.waitFor("the relay to deliver", func() bool { return slices.Contains(b.bodies("manager"), "later") })
		})
	}
	t.Run("a lock held by a process that cannot be identified", func(t *testing.T) {
		b := newSwitchbed(t)
		if err := os.MkdirAll(filepath.Dir(b.lockPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{".cursor", ".outbox-id"} {
			if err := os.WriteFile(b.relayFile(suffix), []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		held, err := store.LockFile(b.lockPath(), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Unlock(held)

		remove(t, b)
	})
}
