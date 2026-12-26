package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// pullWithHooks runs one pull with the given clock, caught-up decision and
// cursor writer.
func (rig *pullRig) pullWithHooks(t testing.TB, now func() time.Time, mayExit func() (bool, error), save func(base string, n int64) error) (bool, bool, error) {
	t.Helper()
	var wire bytes.Buffer
	_, err := rig.remote.WriteOutboxBatch(&wire, rig.cursor, []string{"host"}, true, true, true, true)
	if err != nil && !errors.Is(err, store.ErrOutboxCursorRefused) {
		t.Fatal(err)
	}
	if err := os.WriteFile(rig.wire, wire.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if mayExit == nil {
		mayExit = func() (bool, error) { return true, nil }
	}
	names := rig.names(t0)
	names.now = now
	p := &puller{
		svc: rig.svc, machine: "rpi", names: names, base: rig.base,
		cursor: rig.cursor, dealt: &rig.dealt, log: rig.log,
		now: now, saveCursor: save,
	}
	done, progressed, err := p.pull(context.Background(), rig.log, mayExit)
	rig.cursor = p.cursor
	return done, progressed, err
}

// deliveredReplay leaves messages delivered in the local mailbox and a fresh
// Relay with no saved cursor, so the next pull skips every one of them.
func deliveredReplay(t *testing.T, rig *pullRig, messages int) []int64 {
	t.Helper()
	for i := range messages {
		appendStreamMessageTo(t, rig.remote, "host", "boss", fmt.Sprintf("message %d", i))
	}
	rig.settle(t, t0)
	ends := boundaries(t, rig.remote)
	rig.forgetCursor(t)
	return ends
}

func TestPullSavesSkippedCursorPeriodically(t *testing.T) {
	rig, _ := bossRig(t)
	ends := deliveredReplay(t, rig, 12)

	clock := t0
	var saves []struct {
		at time.Time
		n  int64
	}
	now := func() time.Time {
		clock = clock.Add(200 * time.Millisecond)
		return clock
	}
	save := func(base string, n int64) error {
		saves = append(saves, struct {
			at time.Time
			n  int64
		}{clock, n})
		return writeCursor(base, n)
	}
	done, _, err := rig.pullWithHooks(t, now, nil, save)
	if err != nil || !done {
		t.Fatalf("pull done=%v err=%v, want caught up", done, err)
	}
	end := ends[len(ends)-1]
	var intermediate int
	for _, s := range saves {
		if s.n < end {
			intermediate++
		}
	}
	if intermediate == 0 {
		t.Fatalf("skipping saved only %v, want saves before the watermark at %d", saves, end)
	}
	for i := 1; i < len(saves); i++ {
		if gap := saves[i].at.Sub(saves[i-1].at); gap > 1500*time.Millisecond {
			t.Fatalf("saves %v left a gap of %v, want at most about a second", saves, gap)
		}
	}
}

func TestPullSavesSkippedCursorWhenTheStreamIsCaughtUp(t *testing.T) {
	rig, _ := bossRig(t)
	ends := deliveredReplay(t, rig, 3)
	end := ends[len(ends)-1]

	var savedAtCatchUp int64
	mayExit := func() (bool, error) {
		n, err := readCursor(rig.base)
		if err != nil {
			return false, err
		}
		savedAtCatchUp = n
		return true, nil
	}
	done, progressed, err := rig.pullWithHooks(t, func() time.Time { return t0 }, mayExit, nil)
	if err != nil || !done {
		t.Fatalf("pull done=%v progressed=%v err=%v, want caught up", done, progressed, err)
	}
	if savedAtCatchUp != end {
		t.Fatalf("cursor at catch-up = %d, want %d", savedAtCatchUp, end)
	}
}

func TestPullSavesSkippedCursorWhenItReturnsAnError(t *testing.T) {
	rig, _ := bossRig(t)
	appendStreamMessageTo(t, rig.remote, "host", "boss", "done")
	rig.settle(t, t0)
	firstEnd := boundaries(t, rig.remote)[0]

	upstream, err := addr.Parse("recado+upstream://host/boss")
	if err != nil {
		t.Fatal(err)
	}
	invalid, err := envelope.New(addr.Address{Machine: "other", Agent: "worker"}, upstream, envelope.KindMessage, "bad", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.remote.AppendOutbox(invalid); err != nil {
		t.Fatal(err)
	}
	rig.forgetCursor(t)

	_, _, err = rig.pullWithHooks(t, func() time.Time { return t0 }, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid remote sender") {
		t.Fatalf("pull = %v, want the invalid remote sender error", err)
	}
	saved, readErr := readCursor(rig.base)
	if readErr != nil || saved != firstEnd {
		t.Fatalf("saved cursor = %d, %v; want %d", saved, readErr, firstEnd)
	}
}

func TestPullReportsProgressOnlyWhenACursorSaveWorked(t *testing.T) {
	t.Run("every save fails", func(t *testing.T) {
		rig, _ := bossRig(t)
		deliveredReplay(t, rig, 3)
		saveErr := errors.New("save failed")
		done, progressed, err := rig.pullWithHooks(t, func() time.Time { return t0 }, nil, func(string, int64) error {
			return saveErr
		})
		if !errors.Is(err, saveErr) {
			t.Fatalf("pull done=%v progressed=%v err=%v, want the save error", done, progressed, err)
		}
		if progressed {
			t.Error("pull reported progress with no saved cursor")
		}
	})

	t.Run("one save works", func(t *testing.T) {
		rig, _ := bossRig(t)
		deliveredReplay(t, rig, 3)
		done, progressed, err := rig.pullWithHooks(t, func() time.Time { return t0 }, nil, nil)
		if err != nil || !done {
			t.Fatalf("pull done=%v progressed=%v err=%v, want caught up", done, progressed, err)
		}
		if !progressed {
			t.Error("pull reported no progress after a saved cursor")
		}
	})
}
