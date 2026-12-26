package relay

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

const (
	bossID      = "a1111111"
	successorID = "b2222222"
)

// newRelay makes the rig's next pull that of a relay process that has pulled
// nothing yet.
func (rig *pullRig) newRelay() { rig.dealt = dealtWith{} }

// bossRig has a live agent named boss, and every push to any agent counted.
func bossRig(t *testing.T) (*pullRig, *harness.Fake) {
	t.Helper()
	rig := newPullRig(t)
	fake := &harness.Fake{Dir: t.TempDir(), Queue: true}
	rig.svc.Harnesses = harness.Set{fake}
	register(t, rig, bossID, "boss")
	return rig, fake
}

func register(t *testing.T, rig *pullRig, id, name string) {
	t.Helper()
	if err := rig.local.Register(store.Agent{ID: id, Name: name, Harness: "fake", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
}

func end(t *testing.T, rig *pullRig, id string) {
	t.Helper()
	agent, err := rig.local.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	agent.PID = 0
	if err := rig.local.Rewrite(agent); err != nil {
		t.Fatal(err)
	}
}

// forgetCursor is what `machine rm` then `machine add` leave behind: a new
// relay that reads the outbox from the start.
func (rig *pullRig) forgetCursor(t *testing.T) {
	t.Helper()
	for _, path := range []string{rig.base + ".cursor", rig.base + ".outbox-id"} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	rig.cursor = 0
	rig.newRelay()
}

func pushCount(t *testing.T, fake *harness.Fake) int {
	t.Helper()
	pushes, err := fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	return len(pushes)
}

// nothingRepeated fails unless the replay left no mailbox line, push, record,
// notice or waiting failure behind.
func nothingRepeated(t *testing.T, rig *pullRig, fake *harness.Fake, pushes, records int) {
	t.Helper()
	nothingWithNotices(t, rig, fake, pushes, records, records)
}

func nothingWithNotices(t *testing.T, rig *pullRig, fake *harness.Fake, pushes, records, notices int) {
	t.Helper()
	if got := pushCount(t, fake); got != pushes {
		t.Errorf("%d pushes after the replay, want %d", got, pushes)
	}
	if got := rig.records(t); len(got) != records {
		t.Errorf("%d undeliverable records after the replay, want %d: %+v", len(got), records, got)
	}
	if got := rig.notices(t); len(got) != notices {
		t.Errorf("%d notices after the replay, want %d: %+v", len(got), notices, got)
	}
	failing, _, err := readFailures(rig.base + ".undeliverable-state")
	if err != nil || len(failing) != 0 {
		t.Errorf("still failing after the replay: %v, %v", failing, err)
	}
}

func TestPullReplaySkipsAMessageWhoseRecipientNowResolvesElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name, to string
		// successor is the id that to resolves to once the recipient ended.
		successor string
		// twin is a second ended agent that to matches, so that none holds it.
		twin string
	}{
		{name: "name taken by a successor", to: "boss", successor: "b2222222"},
		{name: "name with no holder", to: "boss"},
		{name: "id prefix taken by a successor", to: "a1111", successor: "a1111222"},
		{name: "id prefix with no holder", to: "a1111", twin: "a1111333"},
		{name: "id suffix taken by a successor", to: "11111", successor: "c3311111"},
		{name: "id suffix with no holder", to: "11111", twin: "d4411111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, fake := bossRig(t)
			appendStreamMessageTo(t, rig.remote, "host", tc.to, "done")
			rig.settle(t, t0)
			size := rig.cursor
			end(t, rig, bossID)
			if tc.successor != "" {
				register(t, rig, tc.successor, "boss")
			}
			if tc.twin != "" {
				register(t, rig, tc.twin, "")
				end(t, rig, tc.twin)
			}

			rig.forgetCursor(t)
			rig.settle(t, t0.Add(time.Hour))

			if tc.successor != "" {
				if got := rig.bodies(t, tc.successor); len(got) != 0 {
					t.Errorf("the successor got %q", got)
				}
			}
			if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"done"}) {
				t.Errorf("the recipient has %q", got)
			}
			nothingRepeated(t, rig, fake, 1, 0)
			if rig.cursor != size {
				t.Errorf("cursor = %d, want %d", rig.cursor, size)
			}
		})
	}
}

// The message behind a recorded one is new, so only the record's own grace
// period could hold it back.
func TestPullReplayPassesARecordedUndeliverableMessageAtOnce(t *testing.T) {
	for name, registered := range map[string]bool{"recipient still unknown": false, "recipient registered since": true} {
		t.Run(name, func(t *testing.T) {
			rig, fake := bossRig(t)
			appendStreamMessageTo(t, rig.remote, "host", "ghost", "lost")
			rig.settle(t, t0)
			appendStreamMessageTo(t, rig.remote, "host", "boss", "behind")
			if registered {
				register(t, rig, successorID, "ghost")
			}

			rig.forgetCursor(t)
			if done, err := rig.pull(t, t0.Add(time.Hour)); !done || err != nil {
				t.Errorf("first pull of the replay: done=%v err=%v", done, err)
			}

			if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"behind"}) {
				t.Errorf("boss got %q", got)
			}
			if registered {
				if got := rig.bodies(t, successorID); len(got) != 0 {
					t.Errorf("ghost got %q", got)
				}
			}
			nothingRepeated(t, rig, fake, 1, 1)
		})
	}
}

// A relay that dies leaves any earlier position saved: the cursor is behind
// what it delivered or recorded.
func TestPullANewRelayContinuesAReplayFromAnyPosition(t *testing.T) {
	rig, fake := bossRig(t)
	for _, to := range []string{"boss", "ghost", "boss"} {
		appendStreamMessageTo(t, rig.remote, "host", to, "for "+to)
	}
	rig.settle(t, t0)
	ends := boundaries(t, rig.remote)
	end(t, rig, bossID)
	register(t, rig, successorID, "boss")
	for i, cursor := range append([]int64{0}, ends...) {
		rig.staleCursor(t, cursor)
		rig.newRelay()
		rig.settle(t, t0.Add(time.Duration(i+1)*time.Hour))
		if got := rig.bodies(t, successorID); len(got) != 0 {
			t.Fatalf("from cursor %d the successor got %q", cursor, got)
		}
		nothingRepeated(t, rig, fake, 2, 1)
		if rig.cursor != ends[len(ends)-1] {
			t.Fatalf("from cursor %d it ended at %d", cursor, rig.cursor)
		}
	}
}

// The same relay reads the outbox again, so it has to remember what it dealt
// with itself after it first looked.
func TestPullReplayInTheSameRelaySkipsWhatItDealtWith(t *testing.T) {
	rig, fake := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "first")
	rig.settle(t, t0)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "second")
	appendStreamMessageTo(t, rig.remote, "host", "ghost", "lost")
	rig.settle(t, t0)
	end(t, rig, bossID)
	register(t, rig, successorID, "boss")
	register(t, rig, "e5555555", "ghost")

	rig.staleCursor(t, rig.cursor+1)
	rig.settle(t, t0.Add(time.Hour))

	for _, id := range []string{successorID, "e5555555"} {
		if got := rig.bodies(t, id); len(got) != 0 {
			t.Errorf("%s got %q", id, got)
		}
	}
	nothingRepeated(t, rig, fake, 2, 1)
}

// The mailbox has the message but the delivery failed after storing it, so the
// relay tries it again.
func TestPullSkipsAMessageStoredByADeliveryThatFailed(t *testing.T) {
	rig, _ := bossRig(t)
	receipts := filepath.Join(rig.local.Root(), "mail", bossID, "receipts.jsonl")
	if err := os.MkdirAll(filepath.Dir(receipts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receipts, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	if _, err := rig.pull(t, t0); err == nil {
		t.Fatal("the delivery did not fail")
	}
	end(t, rig, bossID)
	register(t, rig, successorID, "boss")

	rig.settle(t, t0)

	if got := rig.bodies(t, successorID); len(got) != 0 {
		t.Errorf("the successor got %q", got)
	}
	if rig.cursor != boundaries(t, rig.remote)[0] {
		t.Errorf("cursor = %d", rig.cursor)
	}
}

func TestPullReplayStillDeliversANewMessage(t *testing.T) {
	rig, _ := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "old")
	rig.settle(t, t0)
	end(t, rig, bossID)
	register(t, rig, successorID, "boss")
	appendStreamMessageTo(t, rig.remote, "host", "boss", "new")

	rig.forgetCursor(t)
	rig.settle(t, t0.Add(time.Hour))

	if got := rig.bodies(t, successorID); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("the successor got %q, want only the new message", got)
	}
}

func TestPullReplayReadsAroundDamagedMailboxes(t *testing.T) {
	rig, fake := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	rig.settle(t, t0)
	end(t, rig, bossID)
	register(t, rig, successorID, "boss")
	inbox := filepath.Join(rig.local.Root(), "mail", bossID, "inbox.jsonl")
	held, err := os.ReadFile(inbox)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inbox, slices.Concat([]byte("garbage\n"), held, []byte(`{"torn`)), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(rig.local.Root(), "mail", "f6666666", "inbox.jsonl")
	if err := os.MkdirAll(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}

	rig.forgetCursor(t)
	rig.settle(t, t0.Add(time.Hour))

	if got := rig.bodies(t, successorID); len(got) != 0 {
		t.Errorf("the successor got %q", got)
	}
	nothingRepeated(t, rig, fake, 1, 0)
	for _, path := range []string{inbox, unreadable} {
		if !strings.Contains(rig.logged(t), path) {
			t.Errorf("the log does not name %s: %s", path, rig.logged(t))
		}
	}
}

func TestPullSkipsAMessageRecordedByAPullThatThenFailed(t *testing.T) {
	rig, fake := bossRig(t)
	lost := appendStreamMessageTo(t, rig.remote, "host", "ghost", "lost")
	if _, err := rig.pull(t, t0); err == nil {
		t.Fatal("pull = nil, want the grace period")
	}
	// With the directory read-only the record can still be appended, but the
	// first failure cannot be cleared.
	for _, path := range []string{rig.base + ".undeliverable", rig.delivered} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(rig.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(rig.dir, 0o700) })
	if _, err := rig.pull(t, t0.Add(undeliverableGrace)); err == nil {
		t.Fatal("pull = nil, want the state file to fail")
	}
	if got := recordedIDs(rig.records(t)); !slices.Equal(got, []string{lost.ID}) {
		t.Fatalf("recorded %v, want %v", got, lost.ID)
	}
	if err := os.Chmod(rig.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	register(t, rig, "d4444444", "ghost")
	pushes := pushCount(t, fake)

	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull done=%v err=%v, want caught up", done, err)
	}
	if got := rig.bodies(t, "d4444444"); len(got) != 0 {
		t.Fatalf("ghost got %q, want nothing already recorded", got)
	}
	// The earlier pull sent the notice before it failed to clear the failure.
	// Nothing records that it was sent, so the replay sends it once more.
	nothingWithNotices(t, rig, fake, pushes, 1, 2)
}

func TestPullSendsTheNoticeOfAMessageLeftRecordedAndFailing(t *testing.T) {
	rig, _ := bossRig(t)
	lost := appendStreamMessageTo(t, rig.remote, "host", "ghost", "lost")
	if _, err := rig.pull(t, t0); err == nil {
		t.Fatal("pull = nil, want the grace period")
	}
	// A Relay killed after recording the message undeliverable and before
	// sending its notice leaves the record and the first failure behind.
	rec := undeliverableRecord{Envelope: lost, Reason: "unknown agent", Time: envelope.FormatTime(t0.Add(undeliverableGrace))}
	if _, err := appendUndeliverable(rig.local, rig.base+".undeliverable", rec); err != nil {
		t.Fatal(err)
	}
	rig.newRelay()
	rig.cursor = 0

	if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
		t.Fatalf("pull done=%v err=%v, want caught up", done, err)
	}
	notices := rig.notices(t)
	if len(notices) != 1 || notices[0].Kind != envelope.KindUndeliverable || !strings.Contains(notices[0].Body, "unknown agent") {
		t.Fatalf("notices = %+v, want one undeliverable notice", notices)
	}
	if failing, _, err := readFailures(rig.base + ".undeliverable-state"); err != nil || len(failing) != 0 {
		t.Fatalf("still failing after the recovered notice: %v, %v", failing, err)
	}
}

func TestPullReplayAfterACrashNoticeHidesRecordedLocalPaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, rig *pullRig) (envelope.Envelope, string, []string, string)
	}{
		{
			name: "ambiguous name",
			setup: func(t *testing.T, rig *pullRig) (envelope.Envelope, string, []string, string) {
				ambiguousReviewers(t, rig.local)
				lost := appendStreamMessageTo(t, rig.remote, "host", "reviewer", "lost")
				if _, err := rig.pull(t, t0); err == nil {
					t.Fatal("pull = nil, want the grace period")
				}
				_, cause := rig.local.ResolveRecipient("reviewer")
				if cause == nil {
					t.Fatal("reviewer resolved, want ambiguity")
				}
				reason := cause.Error()
				secrets := []string{"reviewer-one", "reviewer-two", "/work/reviewer-one-dir", "/work/reviewer-two-dir"}
				for _, secret := range secrets {
					if !strings.Contains(reason, secret) {
						t.Fatalf("reason %q does not carry %q", reason, secret)
					}
				}
				return lost, reason, secrets, "matches more than one agent"
			},
		},
		{
			name: "damaged registry entry",
			setup: func(t *testing.T, rig *pullRig) (envelope.Envelope, string, []string, string) {
				damaged := filepath.Join(rig.local.Root(), "agents", "broken-77.json")
				if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
				lost := appendStreamMessageTo(t, rig.remote, "host", "broken-77", "lost")
				if _, err := rig.pull(t, t0); err == nil {
					t.Fatal("pull = nil, want the grace period")
				}
				_, cause := rig.local.ResolveRecipient("broken-77")
				if cause == nil {
					t.Fatal("broken-77 resolved, want a damaged entry")
				}
				reason := "damaged registry entry: " + cause.Error()
				secrets := []string{"agents/", "broken-77.json"}
				for _, secret := range secrets {
					if !strings.Contains(reason, secret) {
						t.Fatalf("reason %q does not carry %q", reason, secret)
					}
				}
				return lost, reason, secrets, "the registry entry for agent"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, _ := bossRig(t)
			lost, reason, secrets, visible := tc.setup(t, rig)
			rec := undeliverableRecord{Envelope: lost, Reason: reason, Time: envelope.FormatTime(t0.Add(undeliverableGrace))}
			if _, err := appendUndeliverable(rig.local, rig.base+".undeliverable", rec); err != nil {
				t.Fatal(err)
			}
			rig.newRelay()
			rig.cursor = 0

			if done, err := rig.pull(t, t0.Add(undeliverableGrace)); err != nil || !done {
				t.Fatalf("pull done=%v err=%v, want caught up", done, err)
			}
			notices := rig.notices(t)
			if len(notices) != 1 || notices[0].Kind != envelope.KindUndeliverable || !strings.Contains(notices[0].Body, visible) {
				t.Fatalf("notices = %+v, want one undeliverable notice with %q", notices, visible)
			}
			for _, secret := range secrets {
				if strings.Contains(notices[0].Body, secret) {
					t.Fatalf("notice tells the other machine %q: %s", secret, notices[0].Body)
				}
			}
		})
	}
}

func TestPullReplayAfterTheOutboxIDChangesSkipsWhatItDelivered(t *testing.T) {
	rig, fake := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "first")
	rig.settle(t, t0)
	path := filepath.Join(rig.remote.Root(), "outbox.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	second := appendStreamMessageTo(t, rig.remote, "host", "boss", "second")
	rig.newRelay()

	if done, err := rig.pull(t, t0.Add(time.Hour)); !errors.Is(err, store.ErrOutboxReset) {
		t.Fatalf("pull after the id changed done=%v err=%v, want a reset", done, err)
	}
	rig.settle(t, t0.Add(2*time.Hour))

	if got := rig.bodies(t, bossID); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("boss got %q, want both messages once", got)
	}
	if _, id := rig.saved(t); id != second.ID {
		t.Fatalf("saved outbox id = %q, want %q", id, second.ID)
	}
	nothingRepeated(t, rig, fake, 2, 0)
}
