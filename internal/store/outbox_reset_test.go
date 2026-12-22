package store_test

import (
	"bytes"
	"errors"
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
	records, size, _, err := st.ReadOutbox(0, "host")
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
					_, err := st.WriteOutboxBatch(&wire, memory, "host", true, true)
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
