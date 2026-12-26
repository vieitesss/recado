package store_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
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

func TestReadOutboxRecomputesIDAfterASameSizeRewrite(t *testing.T) {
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
	want := first.Records[1].Envelope.ID
	path := filepath.Join(root, "outbox.jsonl")
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := st.ReadOutbox(first.End, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if after.ID != want {
		t.Fatalf("id = %q, want %q after rewriting the first record", after.ID, want)
	}
}

func TestReadOutboxIdlePollPastMtimeWindowReadsNoRecordBytes(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "outbox.jsonl")
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	reads := 0
	var bytesRead int64
	store.OnOutboxIDRead(st, func() { reads++ })
	store.OnOutboxIDBytes(st, func(n int64) { bytesRead += n })
	first, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 || bytesRead == 0 || first.ID != env.ID {
		t.Fatalf("first read: decodes=%d bytes=%d id=%q, want 1, some bytes and %s", reads, bytesRead, first.ID, env.ID)
	}
	bytesRead = 0
	for i := range 3 {
		idle, err := st.ReadOutbox(first.End, []string{"host"})
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 || idle.ID != env.ID {
			t.Fatalf("idle poll %d: decodes=%d id=%q, want no decode and %s", i, reads, idle.ID, env.ID)
		}
	}
	if bytesRead != 0 {
		t.Fatalf("idle polls read %d record bytes, want 0", bytesRead)
	}
}

func TestReadOutboxDoesNotTrustACacheThatWasNotOldWhenRead(t *testing.T) {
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
	path := filepath.Join(root, "outbox.jsonl")
	mtime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	now := mtime.Add(time.Second)
	t.Cleanup(store.SetOutboxClock(st, func() time.Time { return now }))
	first, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	want := first.Records[1].Envelope.ID
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	now = mtime.Add(3 * time.Second)
	after, err := st.ReadOutbox(first.End, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if after.ID != want {
		t.Fatalf("id = %q, want %q after rewriting the first record", after.ID, want)
	}
}

func TestReadOutboxCountsCheckedEvidenceAsOldPastTheWindow(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	env := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "outbox.jsonl")
	mtime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	now := mtime.Add(time.Second)
	t.Cleanup(store.SetOutboxClock(st, func() time.Time { return now }))
	reads := 0
	var bytesRead int64
	store.OnOutboxIDRead(st, func() { reads++ })
	store.OnOutboxIDBytes(st, func(n int64) { bytesRead += n })
	first, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 || bytesRead == 0 || first.ID != env.ID {
		t.Fatalf("first read: decodes=%d bytes=%d id=%q, want 1, some bytes and %s", reads, bytesRead, first.ID, env.ID)
	}
	bytesRead = 0
	now = mtime.Add(3 * time.Second)
	second, err := st.ReadOutbox(first.End, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 || second.ID != env.ID {
		t.Fatalf("second read: decodes=%d id=%q, want no decode and %s", reads, second.ID, env.ID)
	}
	if bytesRead == 0 {
		t.Fatal("a cache that was not old when read checked no bytes past the window")
	}
	bytesRead = 0
	for i := range 3 {
		idle, err := st.ReadOutbox(first.End, []string{"host"})
		if err != nil {
			t.Fatal(err)
		}
		if reads != 1 || idle.ID != env.ID {
			t.Fatalf("idle poll %d: decodes=%d id=%q, want no decode and %s", i, reads, idle.ID, env.ID)
		}
	}
	if bytesRead != 0 {
		t.Fatalf("idle polls after the check read %d record bytes, want 0", bytesRead)
	}
}
