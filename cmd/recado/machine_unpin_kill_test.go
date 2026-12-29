package main

import (
	"bytes"
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

const unpinHeld = 20

// killRecado is a hook line that ends the recado that ran ssh. The stand-in
// ends too: left running it would take the next run's hook.
const killRecado = `kill -9 $PPID; exit 1`

// holdBothWays leaves unpinHeld messages held on each side and returns what
// each mailbox is to hold, in order, ending with the body sent by
// sendAfterwards.
func (b *unpinBed) holdBothWays() (toWorker, toAsker []string) {
	b.t.Helper()
	for i := range unpinHeld {
		toWorker = append(toWorker, fmt.Sprintf("a%02d", i))
		toAsker = append(toAsker, fmt.Sprintf("b%02d", i))
	}
	b.hold(b.alpha, "asker", "recado://beta/worker", toWorker...)
	b.hold(b.beta, "worker", "recado://alpha/asker", toAsker...)
	return append(toWorker, "end"), append(toAsker, "end")
}

// sendAfterwards sends one more message each way and checks both mailboxes. It
// comes last in the Outbox, so once it is there the Relay has taken every record
// before it, repeats included.
func (b *unpinBed) sendAfterwards(toWorker, toAsker []string) {
	b.t.Helper()
	b.mustBePinned(b.alpha, "beta", false)
	b.mustBePinned(b.beta, "alpha", false)
	b.send(b.alpha, "asker", "send", "recado://beta/worker", "end")
	b.send(b.beta, "worker", "send", "recado://alpha/asker", "end")
	arrives(b.t, b.beta, "worker", toWorker...)
	arrives(b.t, b.alpha, "asker", toAsker...)
}

// startUnpin runs alpha's unpin of beta in a process group of its own, which
// ssh and the recado it runs on the other side belong to.
func (b *unpinBed) startUnpin() (*osExec.Cmd, *bytes.Buffer) {
	b.t.Helper()
	cmd := b.alpha.command(b.alpha.bin, "machine", "unpin", "beta")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	})
	return cmd, &out
}

// killBothAt runs unpin and ends it, on both sides, once reached.
func (b *unpinBed) killBothAt(what string, reached func() bool) {
	b.t.Helper()
	cmd, out := b.startUnpin()
	// The window after the pin is gone is short, so look often.
	deadline := time.Now().Add(listenerWait)
	for !reached() {
		if time.Now().After(deadline) {
			b.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Microsecond)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		b.t.Fatalf("kill at %s: %v: %s", what, err, out)
	}
	_ = cmd.Wait()
}

// lock takes the lock an unpin needs next, so that it stops there.
func (b *unpinBed) lock(path string) (release func()) {
	b.t.Helper()
	f, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		b.t.Fatal(err)
	}
	release = func() {
		if f != nil {
			store.Unlock(f)
			f = nil
		}
	}
	b.t.Cleanup(release)
	return release
}

// queued counts the held files of bed for other, without the queue's lock.
func (b *unpinBed) queued(bed, other *listenerBed) int {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Join(bed.node.state, "held", other.node.id, "queue"))
	if err != nil {
		b.t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			n++
		}
	}
	return n
}

// queueLocked reports whether a process holds bed's queue for other.
func (b *unpinBed) queueLocked(bed, other *listenerBed) bool {
	b.t.Helper()
	f, err := store.LockFile(filepath.Join(bed.node.state, "held", other.node.id, "queue.lock"), os.O_RDWR, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return true
	}
	store.Unlock(f)
	return false
}

func (b *unpinBed) fileLines(path, containing string) int {
	b.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		b.t.Fatal(err)
	}
	return strings.Count(string(data), containing)
}

func TestUnpinKilledAgainAndAgainDeliversEverythingOnce(t *testing.T) {
	b := newUnpinBed(t)
	toWorker, toAsker := b.holdBothWays()
	outbox := filepath.Join(b.beta.node.state, "outbox.jsonl")
	appended := func() int { return b.fileLines(outbox, "\n") }
	mustHold := func(at string, alpha, beta int) {
		t.Helper()
		if a, bt := b.queued(b.alpha, b.beta), b.queued(b.beta, b.alpha); a != alpha || bt != beta {
			t.Fatalf("%s: alpha holds %d and beta %d, want %d and %d", at, a, bt, alpha, beta)
		}
	}

	// The other side, moving to its Outbox.
	release := b.lock(outbox)
	b.killBothAt("the other side about to write its Outbox", func() bool { return b.queueLocked(b.beta, b.alpha) })
	release()
	mustHold("before the Outbox write", unpinHeld, unpinHeld)
	if got := appended(); got != 0 {
		t.Fatalf("outbox has %d records, want none", got)
	}

	release = b.lock(b.beta.node.machinesPath + ".lock")
	b.killBothAt("the other side's Outbox write", func() bool { return appended() == unpinHeld })
	release()
	mustHold("after the Outbox write", unpinHeld, unpinHeld)
	b.mustBePinned(b.beta, "alpha", true)

	// Should the watch be late, this stops alpha before it delivers anything.
	b.hook("beta", "after", "unpin", killRecado)
	b.killBothAt("the other side's pin gone", func() bool {
		return b.fileLines(b.beta.node.machinesPath, "[peers.alpha]") == 0
	})
	if err := os.Remove(filepath.Join(b.dir, "beta.after")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	t.Logf("killed with the other side unpinned and %d still held there", b.queued(b.beta, b.alpha))
	b.mustBePinned(b.alpha, "beta", true)

	// This side, delivering over its command prefix.
	if got := b.queued(b.alpha, b.beta); got != unpinHeld {
		t.Fatalf("alpha holds %d, want %d", got, unpinHeld)
	}
	for _, at := range []struct {
		when string
		skip int
		left int
	}{
		{"before", 0, 20},
		{"after", 0, 20},
		{"before", 7, 13},
		{"after", 5, 8},
		{"after", 7, 1},
	} {
		name := fmt.Sprintf("%s delivery %d", at.when, at.skip+1)
		b.hook("beta", at.when, "deliver "+strconv.Itoa(at.skip), killRecado)
		if out, errOut, err := b.unpin(b.alpha, "beta"); err == nil {
			t.Fatalf("%s: unpin was not killed: %s%s", name, out, errOut)
		}
		if got := b.queued(b.alpha, b.beta); got != at.left {
			t.Fatalf("%s: alpha holds %d, want %d", name, got, at.left)
		}
	}

	release = b.lock(b.alpha.node.machinesPath + ".lock")
	b.killBothAt("the last held message gone", func() bool { return b.queued(b.alpha, b.beta) == 0 })
	release()
	b.mustBePinned(b.alpha, "beta", true)

	b.mustUnpin(b.alpha, "beta")
	b.sendAfterwards(toWorker, toAsker)
}

func TestUnpinKilledWhileTheOtherSideIsUnpinningDeliversEverythingOnce(t *testing.T) {
	b := newUnpinBed(t)
	toWorker, toAsker := b.holdBothWays()
	outbox := filepath.Join(b.beta.node.state, "outbox.jsonl")

	release := b.lock(b.beta.node.machinesPath + ".lock")
	first, _ := b.startUnpin()
	waitListenerFor(t, "the other side's Outbox write", func() bool { return b.fileLines(outbox, "\n") == unpinHeld })
	// Only this side dies: the other goes on unpinning.
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	if !b.queueLocked(b.beta, b.alpha) {
		t.Fatal("the other side stopped unpinning")
	}

	again, out := b.startUnpin()
	waitListenerFor(t, "the other side to be asked again", func() bool {
		return b.fileLines(filepath.Join(b.dir, "log"), "beta unpin\n") == 2
	})
	release()
	// It may find the other side half way, and then the next run finishes.
	err := again.Wait()
	t.Logf("run while the other side was unpinning: %v: %s", err, out)

	b.mustUnpin(b.alpha, "beta")
	b.sendAfterwards(toWorker, toAsker)
}
