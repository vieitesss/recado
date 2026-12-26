package store_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// A relay may die between any two writes. Whatever it saved, the next start
// must still deliver every message.
func TestOutboxConsumerSurvivesACrashAtAnyWrite(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	to := addr.Address{Machine: "host", Agent: "manager", Upstream: true}
	var ids []string
	for _, body := range []string{"one", "two"} {
		env, err := envelope.New(addr.Local("worker"), to, "message", body, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AppendOutbox(env); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, env.ID)
	}
	batch, err := st.ReadOutbox(0, []string{"host"})
	records, size := batch.Records, batch.End
	if err != nil {
		t.Fatal(err)
	}
	const earlier = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

	for name, start := range map[string]struct {
		cursor   int64
		outboxID string
		want     []string
	}{
		"recreated, cursor on a boundary": {records[0].Offset, earlier, ids},
		"recreated, cursor past the end":  {size + 10, earlier, ids},
		"first outbox id":                 {records[0].Offset, "", ids[1:]},
	} {
		t.Run(name, func(t *testing.T) {
			for crashAt, crashed := 1, true; crashed; crashAt++ {
				cursor, outboxID := start.cursor, start.outboxID
				delivered := map[string]bool{}
				writes := 0
				crashed = false
				save := func(apply func()) error {
					if writes++; writes == crashAt {
						crashed = true
						return errors.New("crash")
					}
					apply()
					return nil
				}
				idle := false
				for attempt := 0; !idle && attempt < 5; attempt++ {
					// A new process knows only what was saved.
					memory := cursor
					var wire bytes.Buffer
					_, err := st.WriteOutboxBatch(&wire, memory, []string{"host"}, true, true, true, false)
					if err != nil && !errors.Is(err, store.ErrOutboxCursorRefused) {
						t.Fatal(err)
					}
					idle, _, _ = store.OutboxConsumer{
						Cursor:       &memory,
						OutboxID:     outboxID,
						Deliver:      func(env envelope.Envelope) error { delivered[env.ID] = true; return nil },
						SaveCursor:   func(n int64) error { return save(func() { cursor = n }) },
						SaveOutboxID: func(id string) error { return save(func() { outboxID = id }) },
						CaughtUp:     func() (bool, error) { return true, nil },
					}.Consume(&wire)
				}
				var got []string
				for _, id := range ids {
					if delivered[id] {
						got = append(got, id)
					}
				}
				if !idle || cursor != size || outboxID != ids[0] || !slices.Equal(got, start.want) {
					t.Fatalf("crash at write %d: idle=%v cursor=%d id=%q delivered %v; want cursor %d id %s delivering %v",
						crashAt, idle, cursor, outboxID, got, size, ids[0], start.want)
				}
			}
		})
	}
}

// Progress resets the relay's backoff, so a reset that could not be saved must
// not report any: it is tried again at once, and fails again.
func TestOutboxConsumerReportsProgressOnlyForAResetItSaved(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), addr.Address{Machine: "host", Agent: "manager", Upstream: true}, "message", "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	full := errors.New("disk full")
	for name, c := range map[string]struct {
		cursorErr, idErr error
		progressed       bool
	}{
		"saved":               {progressed: true},
		"cursor not saved":    {cursorErr: full},
		"outbox id not saved": {idErr: full},
	} {
		t.Run(name, func(t *testing.T) {
			var wire bytes.Buffer
			if _, err := st.WriteOutboxBatch(&wire, 0, []string{"host"}, true, true, true, false); err != nil {
				t.Fatal(err)
			}
			cursor := int64(10)
			_, progressed, err := store.OutboxConsumer{
				Cursor:       &cursor,
				OutboxID:     "01ARZ3NDEKTSV4RRFFQ69G5FAV",
				Deliver:      func(envelope.Envelope) error { t.Error("delivered during a reset"); return nil },
				SaveCursor:   func(int64) error { return c.cursorErr },
				SaveOutboxID: func(string) error { return c.idErr },
				CaughtUp:     func() (bool, error) { return true, nil },
			}.Consume(&wire)
			if err == nil || progressed != c.progressed {
				t.Fatalf("progressed=%v err=%v, want progressed=%v and an error", progressed, err, c.progressed)
			}
		})
	}
}

// The first readable record names the outbox. A damaged one is skipped, and
// what follows the reader's cursor is still read.
func TestReadOutboxPastADamagedFirstRecord(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"one", "two"} {
		env, err := envelope.New(addr.Local("worker"), addr.Address{Machine: "host", Agent: "manager", Upstream: true}, "message", body, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AppendOutbox(env); err != nil {
			t.Fatal(err)
		}
	}
	first, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "outbox.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	batch, err := st.ReadOutbox(first.Records[0].Offset, []string{"host"})
	got, id := batch.Records, batch.ID
	if err != nil || id != first.Records[1].Envelope.ID || len(got) != 1 || got[0].Envelope.Body != "two" {
		t.Fatalf("records=%+v id=%q err=%v, want the second record", got, id, err)
	}
}
