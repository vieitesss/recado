package relay

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

var errSync = errors.New("sync failed")

func (rig *pullRig) inbox(id string) string {
	return filepath.Join(rig.local.Root(), "mail", id, "inbox.jsonl")
}

// watchSyncs replaces the local store's sync. It records each file synced and
// whether the relay had saved a cursor by then, and fails the file named by
// fail.
func (rig *pullRig) watchSyncs(t *testing.T, fail string) *syncs {
	t.Helper()
	got := &syncs{}
	rig.local.Fsync = func(f *os.File) error {
		if info, err := f.Stat(); err != nil || info.IsDir() {
			return err
		}
		got.files = append(got.files, f.Name())
		if _, err := os.Stat(rig.base + ".cursor"); !errors.Is(err, fs.ErrNotExist) {
			got.cursorSaved = true
		}
		if f.Name() == fail {
			return errSync
		}
		return nil
	}
	return got
}

type syncs struct {
	files       []string
	cursorSaved bool
}

// before fails the test unless file alone was synced, while no cursor was saved.
func (s *syncs) before(t *testing.T, file string) {
	t.Helper()
	if want := []string{file}; !slices.Equal(s.files, want) {
		t.Fatalf("synced %q, want %q", s.files, want)
	}
	if s.cursorSaved {
		t.Fatalf("the cursor was saved before %s was synced", file)
	}
}

// refused fails the test unless the pull failed for the sync and saved no
// cursor.
func (rig *pullRig) refused(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errSync) {
		t.Fatalf("pull = %v, want the sync's error", err)
	}
	if saved, err := readCursor(rig.base); err != nil || saved != 0 || rig.cursor != 0 {
		t.Fatalf("cursor = %d, saved %d (%v), want none", rig.cursor, saved, err)
	}
}

func TestPullSavesTheCursorOnlyAfterTheMessageIsSynced(t *testing.T) {
	rig, _ := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	got := rig.watchSyncs(t, "")

	rig.settle(t, t0)

	got.before(t, rig.inbox(bossID))
	if saved, err := readCursor(rig.base); err != nil || saved == 0 {
		t.Fatalf("saved cursor = %d, %v, want the end of the outbox", saved, err)
	}
}

func TestPullWithAFailingSyncStoresNothingAndSavesNoCursor(t *testing.T) {
	rig, fake := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	rig.watchSyncs(t, rig.inbox(bossID))

	_, err := rig.pull(t, t0)

	rig.refused(t, err)
	if data, err := os.ReadFile(rig.inbox(bossID)); err != nil || len(data) != 0 {
		t.Fatalf("inbox = %q, %v, want nothing stored", data, err)
	}
	if got := pushCount(t, fake); got != 0 {
		t.Fatalf("%d pushes of a message that was not stored", got)
	}
}

// A replay skips what was dealt with, and then moves the cursor past it: the
// file that holds the message has to be on disk first. The writer of it may
// have died between its write and its sync.
func TestPullSyncsTheMailboxThatHoldsASkippedMessage(t *testing.T) {
	rig, _ := bossRig(t)
	register(t, rig, successorID, "other")
	appendStreamMessageTo(t, rig.remote, "host", "other", "earlier")
	rig.settle(t, t0)
	rig.remote = streamStore(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	rig.forgetCursor(t)
	rig.settle(t, t0)
	stored := rig.bodies(t, bossID)

	rig.forgetCursor(t)
	rig.watchSyncs(t, rig.inbox(bossID))
	_, err := rig.pull(t, t0)
	rig.refused(t, err)

	got := rig.watchSyncs(t, "")
	rig.settle(t, t0)
	got.before(t, rig.inbox(bossID))
	if after := rig.bodies(t, bossID); !slices.Equal(after, stored) {
		t.Fatalf("mailbox = %q after the replay, want %q", after, stored)
	}
}

// One sync puts the whole mailbox on disk, so a replay of many messages from
// it does not need to sync it again for each one.
func TestPullSyncsASkippedMailboxOnceForManyMessages(t *testing.T) {
	rig, _ := bossRig(t)
	for _, body := range []string{"one", "two", "three"} {
		appendStreamMessageTo(t, rig.remote, "host", "boss", body)
	}
	rig.settle(t, t0)
	rig.forgetCursor(t)

	got := rig.watchSyncs(t, "")
	rig.settle(t, t0)
	got.before(t, rig.inbox(bossID))
	if bodies := rig.bodies(t, bossID); !slices.Equal(bodies, []string{"one", "two", "three"}) {
		t.Fatalf("mailbox = %q after the replay, want the three messages", bodies)
	}
}

// A message the relay could not store is stored after all when an earlier copy
// is in the mailbox, but that copy may not be on disk: the retry skips it, and
// has to sync it.
func TestPullSyncsAStoredMessageWhoseDeliveryFailed(t *testing.T) {
	rig, _ := bossRig(t)
	env := appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	// The relay reads the ids before another writer stores the message and dies
	// before its sync, so it delivers the message and finds it stored.
	if _, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", env.ID, rig.log, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.local.Append(bossID, env, false); err != nil {
		t.Fatal(err)
	}
	rig.watchSyncs(t, rig.inbox(bossID))
	_, err := rig.pull(t, t0)
	rig.refused(t, err)

	_, err = rig.pull(t, t0)

	rig.refused(t, err)
}

func TestPullSyncsTheRecordOfASkippedUndeliverableMessage(t *testing.T) {
	rig, _ := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "ghost", "done")
	rig.settle(t, t0)
	records := rig.base + ".undeliverable"

	rig.forgetCursor(t)
	rig.watchSyncs(t, records)
	_, err := rig.pull(t, t0.Add(time.Hour))
	rig.refused(t, err)

	got := rig.watchSyncs(t, "")
	rig.settle(t, t0.Add(time.Hour))
	got.before(t, records)
}

// The record is written before the relay knows it dealt with the message, so a
// failed sync leaves neither a record nor a cursor, and one already there is
// synced again.
func TestPullRecordsAnUndeliverableMessageOnlyOnceItIsSynced(t *testing.T) {
	rig, _ := bossRig(t)
	env := appendStreamMessageTo(t, rig.remote, "host", "ghost", "done")
	records := rig.base + ".undeliverable"
	pullAfterGrace := func() error {
		t.Helper()
		if _, err := rig.pull(t, t0); err == nil || errors.Is(err, errSync) {
			t.Fatalf("pull within the grace period = %v", err)
		}
		_, err := rig.pull(t, t0.Add(undeliverableGrace))
		return err
	}
	rig.watchSyncs(t, records)

	rig.refused(t, pullAfterGrace())
	if data, err := os.ReadFile(records); err != nil || len(data) != 0 {
		t.Fatalf("records = %q, %v, want none", data, err)
	}

	// A writer that died before its sync leaves the line behind.
	data, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	line := `{"envelope":` + strings.TrimSpace(string(data)) + `,"reason":"gone","time":"2026-01-01T12:00:00.000Z"}` + "\n"
	// The ids are read while there is no record, so the relay tries to record
	// the message again and finds it recorded.
	rig.newRelay()
	if err := os.Remove(records); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.dealt.holder(context.Background(), rig.local, records, env.ID, rig.log, t0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(records, []byte(line), store.FileMode); err != nil {
		t.Fatal(err)
	}
	_, err = rig.pull(t, t0.Add(undeliverableGrace))
	rig.refused(t, err)
	if data, err := os.ReadFile(records); err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatalf("records = %q, %v, want the one line", data, err)
	}
}

// A mailbox removed while the relay runs holds nothing to wait for, and must
// not stop the relay.
func TestPullPassesASkippedMessageWhoseMailboxWasRemoved(t *testing.T) {
	rig, _ := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	rig.settle(t, t0)
	rig.forgetCursor(t)
	// The ids are read while the mailbox is there.
	if _, err := rig.dealt.holder(context.Background(), rig.local, rig.base+".undeliverable", "", rig.log, t0); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(rig.inbox(bossID))); err != nil {
		t.Fatal(err)
	}

	rig.settle(t, t0)

	if saved, err := readCursor(rig.base); err != nil || saved == 0 {
		t.Fatalf("saved cursor = %d, %v, want the end of the outbox", saved, err)
	}
}
