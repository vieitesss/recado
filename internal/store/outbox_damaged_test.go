package store_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func appendOutboxMessage(t *testing.T, st *store.Store, body string) envelope.Envelope {
	t.Helper()
	to := addr.Address{Machine: "host", Agent: "manager", Upstream: true}
	env, err := envelope.New(addr.Local("worker"), to, "message", body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestReadOutboxSkipsBlankAndDamagedLines(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	one := appendOutboxMessage(t, st, "one")
	two := appendOutboxMessage(t, st, "two")
	path := filepath.Join(root, "outbox.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A blank line before the first record, and a damaged complete line between
	// the two records.
	damaged := "{not a record}\n"
	rawOne, err := one.Line()
	if err != nil {
		t.Fatal(err)
	}
	rawTwo, err := two.Line()
	if err != nil {
		t.Fatal(err)
	}
	mixed := "\n" + strings.Replace(string(rawOne), "\n", "\n"+damaged, 1) + string(rawTwo)
	if len(data) == 0 {
		t.Fatal("empty outbox")
	}
	if err := os.WriteFile(path, []byte(mixed), 0o600); err != nil {
		t.Fatal(err)
	}
	batch, err := st.ReadOutbox(0, []string{"host"})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 2 || batch.Records[0].Envelope.Body != "one" || batch.Records[1].Envelope.Body != "two" {
		t.Fatalf("records = %+v", batch.Records)
	}
	if batch.ID != one.ID {
		t.Fatalf("id = %q, want %q", batch.ID, one.ID)
	}
	if batch.End != int64(len(mixed)) {
		t.Fatalf("end = %d, want %d", batch.End, len(mixed))
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != mixed {
		t.Fatalf("outbox changed: %q, %v", got, err)
	}
}
