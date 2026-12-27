package store

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// A writer holds the mailbox lock until its sync succeeds; a sync that fails
// removes the line before releasing the lock. A repeat lookup must wait for
// that, or it sees an id the writer is about to remove.
func TestRepeatLookupWaitsForASyncThatMayFail(t *testing.T) {
	s, root := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "mail", "sub-1", "inbox.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	before := info.Size()
	line, err := message(ulidB, "second").Line()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}

	done := make(chan bool, 1)
	go func() { done <- s.MailboxHolds("sub-1", ulidB) }()
	deadline := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case got := <-done:
			t.Fatalf("lookup returned %t while the writer had not synced and held the mailbox", got)
		default:
		}
		runtime.Gosched()
	}

	// The writer's sync failed: it removes the line before unlocking.
	if err := f.Truncate(before); err != nil {
		t.Fatal(err)
	}
	Unlock(f)
	select {
	case got := <-done:
		if got {
			t.Fatal("lookup found the id the writer removed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not finish after the writer unlocked")
	}
}
