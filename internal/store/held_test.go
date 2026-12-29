package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

func heldTestEnv(t *testing.T, body string, size int) envelope.Envelope {
	t.Helper()
	to, err := addr.Parse("recado://beta/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), to, envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		env.Attachments = []envelope.Attachment{{Name: "big.bin", Data: bytes.Repeat([]byte("x"), size)}}
	}
	return env
}

func heldTestQueueFiles(t *testing.T, root, peerID string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "held", peerID, "queue"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestHeldQueueKeepsOneUnchangedFileAndSmallAttempts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := heldTestEnv(t, "big", 5*1024*1024)
	if err := st.EnqueueHeld("beta1111", env, time.Now()); err != nil {
		t.Fatal(err)
	}
	names := heldTestQueueFiles(t, root, "beta1111")
	if len(names) != 1 {
		t.Fatalf("queue files = %v, want one", names)
	}
	name := names[0]
	entryPath := filepath.Join(root, "held", "beta1111", "queue", name)
	beforeBytes, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeStat, err := os.Stat(entryPath)
	if err != nil {
		t.Fatal(err)
	}

	var syncedOther atomic.Int64
	st.Fsync = func(f *os.File) error {
		if info, serr := f.Stat(); serr == nil && info.Mode().IsRegular() {
			if f.Name() != entryPath {
				syncedOther.Add(info.Size())
			}
		}
		return f.Sync()
	}
	for i := range 100 {
		if err := st.UpdateHeldError("beta1111", env.ID, "unreachable", time.Now().Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	afterNames := heldTestQueueFiles(t, root, "beta1111")
	if len(afterNames) != 1 || afterNames[0] != name {
		t.Fatalf("queue files after retries = %v, want only %s", afterNames, name)
	}
	afterBytes, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("the held message file changed after failed tries")
	}
	afterStat, err := os.Stat(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeStat, afterStat) || !beforeStat.ModTime().Equal(afterStat.ModTime()) {
		t.Errorf("message file was replaced or touched: before=%v after=%v", beforeStat.ModTime(), afterStat.ModTime())
	}

	var besides int64
	err = filepath.Walk(filepath.Join(root, "held", "beta1111"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && path != entryPath {
			besides += info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if besides >= 1<<20 {
		t.Errorf("other held files use %d bytes, want under 1 MB", besides)
	}
	if syncedOther.Load() >= 1<<20 {
		t.Errorf("retries synced %d bytes besides the message, want under 1 MB", syncedOther.Load())
	}
	msgs, err := st.HeldForPeer("beta1111")
	if err != nil || len(msgs) != 1 || msgs[0].LastError != "unreachable" || msgs[0].LastErrorAt.IsZero() {
		t.Fatalf("held = %+v, %v; want the last error and its time", msgs, err)
	}
}

func TestHeldQueueOrderIgnoresClockAndSameInstant(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	envs := []envelope.Envelope{
		heldTestEnv(t, "first", 0),
		heldTestEnv(t, "second", 0),
		heldTestEnv(t, "third", 0),
	}
	times := []time.Time{base, base, base.Add(-time.Hour)}
	for i, env := range envs {
		if err := st.EnqueueHeld("beta1111", env, times[i]); err != nil {
			t.Fatal(err)
		}
	}
	msgs, err := st.HeldForPeer("beta1111")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("held = %d messages, want 3", len(msgs))
	}
	for i, want := range []string{"first", "second", "third"} {
		if msgs[i].Envelope.Body != want {
			t.Errorf("held[%d] = %q, want %q", i, msgs[i].Envelope.Body, want)
		}
	}
}

func TestHeldDamagedEntryStaysWhenSetAsideFails(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"one", "two"} {
		if err := st.EnqueueHeld("beta1111", heldTestEnv(t, body, 0), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	queueDir := filepath.Join(root, "held", "beta1111", "queue")
	damagedName := "00000000000000000000-damaged"
	damagedPath := filepath.Join(queueDir, damagedName)
	broken := []byte("{not a held message\n")
	if err := os.WriteFile(damagedPath, broken, FileMode); err != nil {
		t.Fatal(err)
	}
	damagedDir := filepath.Join(root, "held", "beta1111", "damaged")
	if err := os.WriteFile(damagedDir, []byte("block the damaged folder"), FileMode); err != nil {
		t.Fatal(err)
	}
	var warn bytes.Buffer
	st.Warn = &warn
	msgs, err := st.HeldForPeer("beta1111")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Envelope.Body != "one" || msgs[1].Envelope.Body != "two" {
		t.Fatalf("held = %+v, want one and two behind the damaged entry", msgs)
	}
	if !strings.Contains(warn.String(), "could not be set aside") {
		t.Errorf("warning = %q, want the failed set-aside reported", warn.String())
	}
	if _, err := os.Stat(damagedPath); err != nil {
		t.Fatalf("damaged entry left the queue despite failed rename: %v", err)
	}

	if err := os.Remove(damagedDir); err != nil {
		t.Fatal(err)
	}
	warn.Reset()
	msgs, err = st.HeldForPeer("beta1111")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("held after set-aside = %+v, want the two valid messages", msgs)
	}
	if !strings.Contains(warn.String(), "damaged entry set aside") {
		t.Errorf("warning = %q, want the set-aside reported", warn.String())
	}
	if _, err := os.Stat(damagedPath); !os.IsNotExist(err) {
		t.Errorf("damaged entry still in queue: %v", err)
	}
	aside, err := os.ReadFile(filepath.Join(damagedDir, damagedName))
	if err != nil || !bytes.Equal(aside, broken) {
		t.Errorf("damaged file = %q, %v; want the broken entry kept", aside, err)
	}
}

func TestHeldRefusalTellsBeforeRemoving(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := heldTestEnv(t, "refused", 0)
	if err := st.EnqueueHeld("beta1111", env, time.Now()); err != nil {
		t.Fatal(err)
	}
	names := heldTestQueueFiles(t, root, "beta1111")
	if len(names) != 1 {
		t.Fatalf("queue files = %v, want one", names)
	}
	entryPath := filepath.Join(root, "held", "beta1111", "queue", names[0])
	calls := 0
	notified, found, err := st.ResolveHeldNotify("beta1111", env.ID, HeldRefused, "unknown agent", func() {
		calls++
		if _, statErr := os.Stat(entryPath); statErr != nil {
			t.Errorf("notice callback ran after removal: %v", statErr)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || notified || !found {
		t.Fatalf("calls=%d notified=%v found=%v, want 1, false, true", calls, notified, found)
	}
	if _, err := os.Stat(entryPath); !os.IsNotExist(err) {
		t.Errorf("entry still in queue after resolve: %v", err)
	}
}

func TestHeldDropRacingEnqueueKeepsOrDropsEveryMessage(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		env := heldTestEnv(t, "racy", 0)
		start := make(chan struct{})
		var dropped []string
		var dropErr, enqErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, dropErr = st.DropHeldForPeer("beta1111", func(env envelope.Envelope) {
				dropped = append(dropped, env.ID)
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			enqErr = st.EnqueueHeld("beta1111", env, time.Now())
		}()
		close(start)
		wg.Wait()
		if dropErr != nil || enqErr != nil {
			t.Fatalf("iteration %d: drop=%v enqueue=%v", i, dropErr, enqErr)
		}
		remaining, err := st.HeldForPeer("beta1111")
		if err != nil {
			t.Fatal(err)
		}
		inDropped := false
		for _, id := range dropped {
			if id == env.ID {
				inDropped = true
			}
		}
		inRemaining := false
		for _, m := range remaining {
			if m.Envelope.ID == env.ID {
				inRemaining = true
			}
		}
		if !inDropped && !inRemaining {
			t.Fatalf("iteration %d: message %s was lost", i, env.ID)
		}
	}
}

func TestHeldStaleOutcomeOfKilledSenderIsCleaned(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := heldTestEnv(t, "delivered", 0)
	waiter, err := st.RegisterHeldWaiter("beta1111", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueHeld("beta1111", env, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ResolveHeld("beta1111", env.ID, HeldStored, ""); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "held", "beta1111")
	resultPath := filepath.Join(dir, "result", env.ID)
	waitingPath := filepath.Join(dir, "waiting", env.ID)
	if _, err := os.Stat(resultPath); err != nil {
		t.Fatalf("outcome was not written: %v", err)
	}
	// Simulate the waiting sender being killed: its lock is gone but its marker
	// and outcome remain.
	if err := waiter.f.Close(); err != nil {
		t.Fatal(err)
	}
	waiter.f = nil
	if _, err := st.HeldForPeer("beta1111"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(resultPath); !os.IsNotExist(err) {
		t.Errorf("stale outcome remains: %v", err)
	}
	if _, err := os.Stat(waitingPath); !os.IsNotExist(err) {
		t.Errorf("stale waiter marker remains: %v", err)
	}
}

// syncedBy returns what f made st sync, as the files were when synced.
func syncedBy(t *testing.T, st *Store, f func()) []os.FileInfo {
	t.Helper()
	var synced []os.FileInfo
	st.Fsync = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		synced = append(synced, info)
		return file.Sync()
	}
	defer func() { st.Fsync = nil }()
	f()
	return synced
}

func assertSynced(t *testing.T, synced []os.FileInfo, paths ...string) {
	t.Helper()
	for _, path := range paths {
		want, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(synced, func(got os.FileInfo) bool { return os.SameFile(got, want) }) {
			t.Errorf("%s was not synced before the call returned", path)
		}
	}
}

func TestHeldMessageAndOutcomeReachTheDisk(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := heldTestEnv(t, "durable", 0)
	waiter, err := st.RegisterHeldWaiter("beta1111", env.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	dir := filepath.Join(root, "held", "beta1111")

	synced := syncedBy(t, st, func() { err = st.EnqueueHeld("beta1111", env, time.Now()) })
	if err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(dir, "queue")
	assertSynced(t, synced, filepath.Join(queue, heldTestQueueFiles(t, root, "beta1111")[0]), queue, dir)

	synced = syncedBy(t, st, func() { _, _, err = st.ResolveHeld("beta1111", env.ID, HeldRefused, "no such agent") })
	if err != nil {
		t.Fatal(err)
	}
	results := filepath.Join(dir, "result")
	assertSynced(t, synced, filepath.Join(results, env.ID), results, dir, queue)
}

func TestAFailedMoveLeavesEveryMessageHeldInOrder(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"first", "second", "third"}
	for i, body := range want {
		if err := st.EnqueueHeld("beta1111", heldTestEnv(t, body, 0), time.Unix(int64(i+1), 0)); err != nil {
			t.Fatal(err)
		}
	}
	failed := errors.New("the move failed")
	if _, err := st.EmptyHeld("beta1111", func([]HeldMessage) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("EmptyHeld = %v, want the move's error", err)
	}
	held, err := st.HeldForPeer("beta1111")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range held {
		got = append(got, m.Envelope.Body)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("held = %q, want %q", got, want)
	}
}
