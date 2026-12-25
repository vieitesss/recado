package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

var t0 = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

// settle pulls until the rig catches up, giving an undeliverable message its
// grace period between attempts.
func (rig *pullRig) settle(t *testing.T, from time.Time) {
	t.Helper()
	var last error
	for i := range 6 {
		done, err := rig.pull(t, from.Add(time.Duration(i)*undeliverableGrace))
		if done && err == nil {
			return
		}
		last = err
	}
	t.Fatalf("never caught up: cursor=%d err=%v", rig.cursor, last)
}

// staleCursor is a relay restarting with a cursor saved for another outbox.
func (rig *pullRig) staleCursor(t *testing.T, cursor int64) {
	t.Helper()
	rig.cursor = cursor
	if err := writeCursor(rig.base, cursor); err != nil {
		t.Fatal(err)
	}
}

// saved is what a restarting relay reads back: the cursor and the outbox id,
// which is empty when none is saved.
func (rig *pullRig) saved(t *testing.T) (cursor int64, outboxID string) {
	t.Helper()
	cursor, err := readCursor(rig.base)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(rig.base + ".outbox-id")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return cursor, strings.TrimSpace(string(data))
}

func (rig *pullRig) logged(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(rig.log.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func removeOutbox(t *testing.T, st *store.Store) {
	t.Helper()
	if err := os.Remove(filepath.Join(st.Root(), "outbox.jsonl")); err != nil {
		t.Fatal(err)
	}
}

// boundaries are the offsets at which a record of the outbox ends.
func boundaries(t *testing.T, st *store.Store) []int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(st.Root(), "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var ends []int64
	for i, b := range data {
		if b == '\n' {
			ends = append(ends, int64(i+1))
		}
	}
	return ends
}

func TestPullDeliversEveryMessageOfARecreatedOutboxOnce(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []string
		lies          func(cursor int64, ends []int64) bool
	}{
		{
			name:   "cursor past the end",
			before: []string{"old-a", "old-b", "old-c"},
			after:  []string{"new-a"},
			lies:   func(c int64, ends []int64) bool { return c > ends[len(ends)-1] },
		},
		{
			name:   "cursor off a line boundary",
			before: []string{"old-a"},
			after:  []string{"a longer message than before", "new-b"},
			lies:   func(c int64, ends []int64) bool { return c < ends[len(ends)-1] && !slices.Contains(ends, c) },
		},
		{
			name:   "cursor on a line boundary",
			before: []string{"old-a"},
			after:  []string{"new-a", "new-b"},
			lies:   func(c int64, ends []int64) bool { return slices.Contains(ends, c) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			for _, body := range tc.before {
				appendStreamMessage(t, rig.remote, "host", body)
			}
			rig.settle(t, t0)

			removeOutbox(t, rig.remote)
			first := appendStreamMessage(t, rig.remote, "host", tc.after[0])
			for _, body := range tc.after[1:] {
				appendStreamMessage(t, rig.remote, "host", body)
			}
			ends := boundaries(t, rig.remote)
			if !tc.lies(rig.cursor, ends) {
				t.Fatalf("cursor %d against records ending at %v is not the case under test", rig.cursor, ends)
			}
			rig.settle(t, t0)
			rig.settle(t, t0)

			want := slices.Concat(tc.before, tc.after)
			if got := rig.bodies(t, "manager"); !slices.Equal(got, want) {
				t.Fatalf("manager got %q, want %q", got, want)
			}
			if cursor, id := rig.saved(t); cursor != ends[len(ends)-1] || id != first.ID {
				t.Fatalf("saved cursor=%d id=%q, want %d and %s", cursor, id, ends[len(ends)-1], first.ID)
			}
		})
	}
}

func TestPullRecoversWhenTheOutboxIsMissingAndCreatedLater(t *testing.T) {
	for name, idSaved := range map[string]bool{"with a saved id": true, "with a cursor only": false} {
		t.Run(name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			appendStreamMessage(t, rig.remote, "host", "old")
			rig.settle(t, t0)
			if !idSaved {
				if err := os.Remove(rig.base + ".outbox-id"); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}

			removeOutbox(t, rig.remote)
			rig.settle(t, t0)
			if cursor, id := rig.saved(t); cursor != 0 || id != "" {
				t.Fatalf("saved cursor=%d id=%q with no outbox, want 0 and none", cursor, id)
			}

			created := appendStreamMessage(t, rig.remote, "host", "new")
			rig.settle(t, t0)
			if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"old", "new"}) {
				t.Fatalf("manager got %q", got)
			}
			if _, id := rig.saved(t); id != created.ID {
				t.Fatalf("saved id %q, want %s", id, created.ID)
			}
		})
	}
}

func TestPullReplayHandsNothingOverTwice(t *testing.T) {
	rig := newPullRig(t)
	fake := &harness.Fake{Dir: t.TempDir(), Queue: true}
	rig.svc.Harnesses = harness.Set{fake}
	for _, agent := range []store.Agent{{ID: "manager"}, {ID: "reader"}, {ID: "live", Harness: "fake", PID: os.Getpid()}} {
		if err := rig.local.Register(agent); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"ghost", "manager", "reader", "live"} {
		appendStreamMessageTo(t, rig.remote, "host", agent, "for "+agent)
	}
	rig.settle(t, t0)
	read, err := rig.local.Messages("reader")
	if err != nil || len(read) != 1 {
		t.Fatalf("reader has %+v, %v", read, err)
	}
	if err := rig.local.MarkRead("reader", []string{read[0].Envelope.ID}); err != nil {
		t.Fatal(err)
	}

	state := func() []any {
		t.Helper()
		var all []any
		for _, agent := range []string{"manager", "reader", "live"} {
			messages, err := rig.local.Messages(agent)
			if err != nil || len(messages) != 1 {
				t.Fatalf("%s has %+v, %v; want one message", agent, messages, err)
			}
			all = append(all, messages)
		}
		pushes, err := fake.Pushes()
		if err != nil || len(pushes) != 1 {
			t.Fatalf("%d pushes, %v; want one", len(pushes), err)
		}
		records, notices := rig.records(t), rig.notices(t)
		if len(records) != 1 || len(notices) != 1 {
			t.Fatalf("records = %+v, notices = %+v; want one of each", records, notices)
		}
		return append(all, pushes, records, notices)
	}
	want := state()
	size := rig.cursor

	for i, replay := range []func(){
		func() { rig.staleCursor(t, size+1) },
		func() {
			if err := os.WriteFile(rig.base+".outbox-id", []byte("01ARZ3NDEKTSV4RRFFQ69G5FAV\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		replay()
		rig.settle(t, t0.Add(time.Duration(i+1)*time.Hour))
		if got := state(); !reflect.DeepEqual(got, want) {
			t.Fatalf("after replay %d: %+v, want %+v", i, got, want)
		}
		if rig.cursor != size {
			t.Fatalf("cursor after replay %d = %d, want %d", i, rig.cursor, size)
		}
	}
	if got := strings.Count(rig.logged(t), "reading it again from the start"); got != 0 {
		t.Fatalf("pull wrote %d reset lines itself; the relay logs the error", got)
	}
}

func TestPullUpgradeKeepsTheCursorWhenNoOutboxIDIsSaved(t *testing.T) {
	rig := newPullRig(t)
	if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	first := appendStreamMessage(t, rig.remote, "host", "before the upgrade")
	rig.staleCursor(t, boundaries(t, rig.remote)[0])
	appendStreamMessage(t, rig.remote, "host", "after the upgrade")

	if done, err := rig.pull(t, t0); !done || err != nil {
		t.Fatalf("pull done=%v err=%v, want caught up without a reset", done, err)
	}
	if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"after the upgrade"}) {
		t.Fatalf("manager got %q, want no replay", got)
	}
	if _, id := rig.saved(t); id != first.ID {
		t.Fatalf("saved id %q, want %s", id, first.ID)
	}
}

// pullWire pulls frames exactly as given.
func (rig *pullRig) pullWire(t *testing.T, wire string) (bool, error) {
	t.Helper()
	if err := os.WriteFile(rig.wire, []byte(wire), 0o600); err != nil {
		t.Fatal(err)
	}
	return rig.run(t, t0)
}

// An older remote sends frames that name no outbox.
func TestPullFollowsARemoteThatSendsNoOutboxID(t *testing.T) {
	for name, saved := range map[string]string{"with no saved id": "", "with a saved id": "01ARZ3NDEKTSV4RRFFQ69G5FAV"} {
		t.Run(name, func(t *testing.T) {
			rig := newPullRig(t)
			if err := rig.local.Register(store.Agent{ID: "manager"}); err != nil {
				t.Fatal(err)
			}
			if saved != "" {
				if err := os.WriteFile(rig.base+".outbox-id", []byte(saved+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := appendStreamMessage(t, rig.remote, "host", "old remote")
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			wire := fmt.Sprintf(`{"offset":100,"envelope":%s}`+"\n"+`{"offset":100,"caught_up":true}`+"\n", raw)

			if done, err := rig.pullWire(t, wire); !done || err != nil {
				t.Fatalf("pull done=%v err=%v", done, err)
			}
			if got := rig.bodies(t, "manager"); !slices.Equal(got, []string{"old remote"}) {
				t.Fatalf("manager got %q", got)
			}
			if cursor, id := rig.saved(t); cursor != 100 || id != saved {
				t.Fatalf("saved cursor=%d id=%q, want 100 and %q", cursor, id, saved)
			}
		})
	}
}

// olderRelay reads frames the way a relay that predates outbox ids does: it
// returns the number of envelopes it would deliver, where its cursor ends, and
// whether it saw a watermark.
func olderRelay(wire io.Reader, cursor int64) (delivered int, end int64, caughtUp bool, err error) {
	reader := bufio.NewReader(wire)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return delivered, cursor, caughtUp, nil
		}
		if err != nil {
			return delivered, cursor, caughtUp, err
		}
		var f struct {
			Offset   int64           `json:"offset"`
			Envelope json.RawMessage `json:"envelope,omitempty"`
			CaughtUp bool            `json:"caught_up,omitempty"`
		}
		if err := json.Unmarshal(line, &f); err != nil {
			return delivered, cursor, caughtUp, err
		}
		if f.Offset < cursor {
			return delivered, cursor, caughtUp, errors.New("outbox offset moved backwards")
		}
		if f.Envelope != nil {
			delivered++
		} else if !f.CaughtUp {
			return delivered, cursor, caughtUp, errors.New("invalid outbox frame")
		}
		cursor = f.Offset
		caughtUp = caughtUp || f.CaughtUp
	}
}

func TestOlderRelayAcceptsNewFramesAndRefusesAnInvalidCursor(t *testing.T) {
	remote := streamStore(t)
	appendStreamMessage(t, remote, "host", "one")
	appendStreamMessage(t, remote, "host", "two")
	var wire bytes.Buffer
	size, err := remote.WriteOutboxBatch(&wire, 0, []string{"host"}, true, true, true, false)
	if err != nil {
		t.Fatal(err)
	}
	delivered, end, caughtUp, err := olderRelay(&wire, 0)
	if err != nil || delivered != 2 || end != size || !caughtUp {
		t.Fatalf("normal frames: delivered=%d end=%d caughtUp=%v err=%v", delivered, end, caughtUp, err)
	}

	for _, after := range []int64{size + 1, 1} {
		wire.Reset()
		if _, err := remote.WriteOutboxBatch(&wire, after, []string{"host"}, true, true, true, false); !errors.Is(err, store.ErrOutboxCursorRefused) {
			t.Fatalf("after %d: %v", after, err)
		}
		frame := wire.String()
		for _, cursor := range []int64{after, 0} {
			delivered, end, caughtUp, err := olderRelay(strings.NewReader(frame), cursor)
			if err == nil || delivered != 0 || end != cursor || caughtUp {
				t.Fatalf("%q at cursor %d: delivered=%d end=%d caughtUp=%v err=%v", frame, cursor, delivered, end, caughtUp, err)
			}
		}
	}
}
