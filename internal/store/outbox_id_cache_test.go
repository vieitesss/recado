package store_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

func TestReadOutboxDoesNotDecodeFirstRecordOnIdlePoll(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	reads := 0
	store.OnOutboxIDRead(st, func() { reads++ })
	first, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 || first.ID != env.ID {
		t.Fatalf("first read: decodes=%d id=%q, want 1 and %s", reads, first.ID, env.ID)
	}
	for i := range 3 {
		idle, err := st.ReadOutbox(first.End, []string{"host"})
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 || idle.ID != env.ID {
			t.Fatalf("idle poll %d: decodes=%d id=%q, want no decode and %s", i, reads, idle.ID, env.ID)
		}
	}

	if err := os.Remove(filepath.Join(root, "outbox.jsonl")); err != nil {
		t.Fatal(err)
	}
	recreated := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(recreated); err != nil {
		t.Fatal(err)
	}
	next, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 2 || next.ID != recreated.ID {
		t.Fatalf("recreated outbox: decodes=%d id=%q, want 2 and %s", reads, next.ID, recreated.ID)
	}
	if len(next.Records) != 1 || len(next.Records[0].Envelope.Attachments) != 2 {
		t.Fatalf("recreated records = %+v, want recreated envelope with attachments", next.Records)
	}
}
