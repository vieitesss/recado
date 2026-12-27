package store

import (
	"context"
	"errors"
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

func TestMessageIDsDoesNotWaitOnALockedMailbox(t *testing.T) {
	s, root := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "mail", "sub-1", "inbox.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	line, err := message(ulidB, "second").Line()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}

	type scan struct {
		ids    map[string]string
		locked []string
		err    error
	}
	done := make(chan scan, 1)
	go func() {
		ids, locked, err := s.MessageIDsWithLocked(func(error) {})
		done <- scan{ids: ids, locked: locked, err: err}
	}()
	var got scan
	select {
	case got = <-done:
	case <-time.After(time.Second):
		Unlock(f)
		t.Fatal("MessageIDsWithLocked waited for a locked Mailbox")
	}
	Unlock(f)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if _, ok := got.ids[ulidA]; !ok {
		t.Errorf("ids = %v, want the synced line %s", got.ids, ulidA)
	}
	if _, ok := got.ids[ulidB]; ok {
		t.Errorf("ids = %v, want the unsynced line %s left out", got.ids, ulidB)
	}
	if len(got.locked) != 1 || got.locked[0] != "sub-1" {
		t.Errorf("locked = %v, want sub-1", got.locked)
	}
}

func TestRepeatLookupStopsWaitingWhenContextEnds(t *testing.T) {
	s, root := open(t)
	if err := appendTo(s, "sub-1", message(ulidA, "first")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "mail", "sub-1", "inbox.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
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
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, err := s.MailboxContainsContext(ctx, "sub-1", ulidB)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("MailboxContainsContext = %t, %v; want context deadline", got, err)
	}
	if got {
		t.Fatal("lookup found the unsynced line while the writer held the lock")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("lookup took %v to stop, want under 1s", elapsed)
	}
	if err := f.Truncate(before); err != nil {
		t.Fatal(err)
	}
	Unlock(f)
}

func TestRepeatLookupCountsALineOnceTheWriterSyncsIt(t *testing.T) {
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
	line, err := message(ulidB, "second").Line()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		ok, err := s.MailboxContainsContext(context.Background(), "sub-1", ulidB)
		done <- err == nil && ok
	}()
	select {
	case got := <-done:
		t.Fatalf("lookup returned %t while the writer had not synced and held the mailbox", got)
	case <-time.After(100 * time.Millisecond):
	}
	Unlock(f)
	select {
	case got := <-done:
		if !got {
			t.Fatal("lookup did not find the line after the writer kept it and unlocked")
		}
	case <-time.After(time.Second):
		t.Fatal("lookup did not finish after the writer unlocked")
	}
}
