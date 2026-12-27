package relay

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

type pullResult struct {
	done, progressed bool
	err              error
}

func (rig *pullRig) pullStoppable(at time.Time, stop <-chan struct{}) pullResult {
	var wire bytes.Buffer
	if _, err := rig.remote.WriteOutboxBatch(&wire, rig.cursor, []string{"host"}, true, true, true, true); err != nil && !errors.Is(err, store.ErrOutboxCursorRefused) {
		return pullResult{err: err}
	}
	if err := os.WriteFile(rig.wire, wire.Bytes(), 0o600); err != nil {
		return pullResult{err: err}
	}
	caughtUp := func() (bool, error) { return true, nil }
	p := &puller{
		svc: rig.svc, machine: "rpi", names: rig.names(at), base: rig.base,
		cursor: rig.cursor, dealt: &rig.dealt, log: rig.log,
		now: func() time.Time { return at }, stopSignals: stop,
	}
	done, progressed, err := p.pull(context.Background(), rig.log, caughtUp)
	rig.cursor = p.cursor
	return pullResult{done: done, progressed: progressed, err: err}
}

func createMailbox(t *testing.T, path string, envs ...envelope.Envelope) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range envs {
		line, err := env.Line()
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		if _, err := f.Write(line); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func lockMailbox(t *testing.T, path string) (*os.File, func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		t.Fatal(err)
	}
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			store.Unlock(f)
		}
	}
	t.Cleanup(unlock)
	return f, unlock
}

func TestPullDoesNotWaitOnALockedMailboxWithoutTheMessage(t *testing.T) {
	rig := newPullRig(t)
	register(t, rig, "alice", "alice")
	register(t, rig, "bob", "bob")
	seed, err := envelope.New(addr.Local("worker"), addr.Local("alice"), envelope.KindMessage, "seed", nil)
	if err != nil {
		t.Fatal(err)
	}
	createMailbox(t, rig.inbox("alice"), seed)
	appendStreamMessageTo(t, rig.remote, "host", "bob", "for bob")
	lock, unlock := lockMailbox(t, rig.inbox("alice"))

	result := make(chan pullResult, 1)
	go func() { result <- rig.pullStoppable(t0, nil) }()

	select {
	case got := <-result:
		unlock()
		if got.err != nil || !got.done {
			t.Fatalf("pull done=%v err=%v, want caught up", got.done, got.err)
		}
		if bodies := rig.bodies(t, "bob"); len(bodies) != 1 || bodies[0] != "for bob" {
			t.Fatalf("bob got %q, want the message to another agent", bodies)
		}
	case <-time.After(time.Second):
		unlock()
		select {
		case <-result:
		case <-time.After(5 * time.Second):
		}
		t.Fatal("a locked Mailbox without the message delayed delivery to another agent")
	}
	_ = lock
}

func TestDealtWithAbsorbsALockedMailboxOnceItsLockIsFree(t *testing.T) {
	rig := newPullRig(t)
	register(t, rig, "alice", "alice")
	seed, err := envelope.New(addr.Local("worker"), addr.Local("alice"), envelope.KindMessage, "seed", nil)
	if err != nil {
		t.Fatal(err)
	}
	createMailbox(t, rig.inbox("alice"), seed)
	_, unlock := lockMailbox(t, rig.inbox("alice"))
	other, err := envelope.New(addr.Local("worker"), addr.Local("bob"), envelope.KindMessage, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", other.ID, rig.log, t0); err != nil {
		t.Fatal(err)
	}
	if len(rig.dealt.locked) != 1 || rig.dealt.locked[0] != "alice" {
		t.Fatalf("locked = %v, want alice", rig.dealt.locked)
	}
	if _, ok := rig.dealt.ids[seed.ID]; ok {
		t.Fatalf("ids = %v, want the unsynced line left out", rig.dealt.ids)
	}
	unlock()

	if _, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", other.ID, rig.log, t0); err != nil {
		t.Fatal(err)
	}
	if len(rig.dealt.locked) != 0 {
		t.Fatalf("locked = %v, want the mailbox absorbed", rig.dealt.locked)
	}
	if got := rig.dealt.ids[seed.ID]; got != rig.inbox("alice") {
		t.Fatalf("ids[%s] = %q, want %q", seed.ID, got, rig.inbox("alice"))
	}

	// Once absorbed, later messages use the remembered ids instead of reading
	// the mailbox again.
	if err := os.Remove(rig.inbox("alice")); err != nil {
		t.Fatal(err)
	}
	if got, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", seed.ID, rig.log, t0); err != nil || got != rig.inbox("alice") {
		t.Fatalf("holder = %q, %v; want the absorbed mailbox", got, err)
	}
}

func TestPullStopsWaitingForALockedMailboxThatHoldsTheMessage(t *testing.T) {
	rig := newPullRig(t)
	register(t, rig, "alice", "alice")
	register(t, rig, "bob", "bob")
	held := appendStreamMessageTo(t, rig.remote, "host", "bob", "held")
	inbox := rig.inbox("alice")
	createMailbox(t, inbox)
	f, unlock := lockMailbox(t, inbox)
	line, err := held.Line()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(line); err != nil {
		t.Fatal(err)
	}
	// The writer has not synced this line yet and still holds the lock.
	stop := make(chan struct{})
	result := make(chan pullResult, 1)
	go func() { result <- rig.pullStoppable(t0, stop) }()
	time.Sleep(150 * time.Millisecond)
	close(stop)

	select {
	case got := <-result:
		if !got.done || got.err != nil {
			t.Fatalf("pull done=%v err=%v, want stopped Relay to report done", got.done, got.err)
		}
		if saved, err := readCursor(rig.base); err != nil || saved != 0 {
			t.Fatalf("cursor saved = %d, %v; want nothing acknowledged", saved, err)
		}
		if bodies := rig.bodies(t, "bob"); len(bodies) != 0 {
			t.Fatalf("bob got %q while the lookup waited for the lock", bodies)
		}
	case <-time.After(time.Second):
		if err := f.Truncate(0); err != nil {
			t.Fatal(err)
		}
		unlock()
		select {
		case <-result:
		case <-time.After(5 * time.Second):
		}
		t.Fatal("SIGTERM did not stop the Relay while the lookup waited for a Mailbox lock")
	}

	// The writer's sync failed: it removes its line before unlocking. The next
	// Relay must still deliver the message.
	if err := f.Truncate(0); err != nil {
		t.Fatal(err)
	}
	unlock()
	rig.newRelay()
	if got := rig.pullStoppable(t0, nil); got.err != nil || !got.done {
		t.Fatalf("next pull done=%v err=%v, want caught up", got.done, got.err)
	}
	if bodies := rig.bodies(t, "bob"); len(bodies) != 1 || bodies[0] != "held" {
		t.Fatalf("bob got %q after the writer removed its unsynced line", bodies)
	}
}

func appendRaw(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A locked mailbox that already showed damage when ids were read is not
// reported again when its lock frees up and it is absorbed, while a mailbox
// whose only damage was the unsynced last line still reports once then.
func TestDealtWithLogsEachDamagedMailboxOnce(t *testing.T) {
	rig := newPullRig(t)
	for _, name := range []string{"alice", "bob"} {
		seed, err := envelope.New(addr.Local("worker"), addr.Local(name), envelope.KindMessage, "seed "+name, nil)
		if err != nil {
			t.Fatal(err)
		}
		createMailbox(t, rig.inbox(name), seed)
	}
	appendRaw(t, rig.inbox("alice"), "{broken\nstill broken\n")
	appendRaw(t, rig.inbox("bob"), "{broken\n")
	_, unlockAlice := lockMailbox(t, rig.inbox("alice"))
	_, unlockBob := lockMailbox(t, rig.inbox("bob"))
	other, err := envelope.New(addr.Local("worker"), addr.Local("other"), envelope.KindMessage, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	holder := func() {
		t.Helper()
		if _, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", other.ID, &log, t0); err != nil {
			t.Fatal(err)
		}
	}
	const warning = "a replay may repeat what it cannot read"

	holder()
	if got := strings.Count(log.String(), warning); got != 1 {
		t.Fatalf("warnings = %d, want 1 from alice's unsynced read: %s", got, log.String())
	}
	if !strings.Contains(log.String(), rig.inbox("alice")) || strings.Contains(log.String(), rig.inbox("bob")) {
		t.Fatalf("warnings = %q, want only alice", log.String())
	}

	unlockAlice()
	holder()
	if got := strings.Count(log.String(), warning); got != 1 {
		t.Fatalf("warnings after absorbing alice = %d, want 1: %s", got, log.String())
	}

	unlockBob()
	holder()
	if got := strings.Count(log.String(), warning); got != 2 {
		t.Fatalf("warnings after absorbing bob = %d, want 2: %s", got, log.String())
	}
	for _, name := range []string{"alice", "bob"} {
		if got := strings.Count(log.String(), rig.inbox(name)); got != 1 {
			t.Fatalf("%s appears %d times, want one warning: %s", name, got, log.String())
		}
	}
}
