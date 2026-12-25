package store_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func appendUpstream(t *testing.T, st *store.Store, machine, body string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local("worker"), addr.Address{Machine: machine, Agent: "manager", Upstream: true}, "message", body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestReadOutboxKeepsEveryNameAndCountsTheOthers(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	appendUpstream(t, st, "old-host", "legacy")
	appendUpstream(t, st, "stranger", "skipped 1")
	appendUpstream(t, st, "id1", "by id")
	appendUpstream(t, st, "stranger", "skipped 2")
	appendUpstream(t, st, "other", "skipped 3")
	batch, err := st.ReadOutbox(0, []string{"old-host", "id1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 2 || batch.Records[0].Envelope.Body != "legacy" || batch.Records[1].Envelope.Body != "by id" {
		t.Fatalf("records = %+v", batch.Records)
	}
	if batch.Records[0].Others != nil || !reflect.DeepEqual(batch.Records[1].Others, map[string]int{"stranger": 1}) {
		t.Fatalf("others before records = %v, %v", batch.Records[0].Others, batch.Records[1].Others)
	}
	if !reflect.DeepEqual(batch.Others, map[string]int{"stranger": 1, "other": 1}) {
		t.Fatalf("trailing others = %v", batch.Others)
	}
}

func TestWatermarkAndRecordFramesNameSkippedUpstreams(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	appendUpstream(t, st, "stranger", "skipped")
	appendUpstream(t, st, "id1", "mine")
	appendUpstream(t, st, "other", "skipped")
	var wire bytes.Buffer
	if _, err := st.WriteOutboxBatch(&wire, 0, []string{"id1"}, true, true, true, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(wire.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"others":{"stranger":1}`) || !strings.Contains(lines[1], `"others":{"other":1}`) || !strings.Contains(lines[1], `"caught_up":true`) {
		t.Fatalf("wire = %s", wire.String())
	}
}

func TestOutboxConsumerStopsBeforeSkippedNamesItRejects(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	appendUpstream(t, st, "new-host", "skipped by a stale filter")
	appendUpstream(t, st, "id1", "mine")
	var wire bytes.Buffer
	if _, err := st.WriteOutboxBatch(&wire, 0, []string{"id1"}, true, true, true, false); err != nil {
		t.Fatal(err)
	}
	stale := errors.New("stale filter")
	var cursor int64
	var seen []map[string]int
	consumer := store.OutboxConsumer{
		Cursor:     &cursor,
		Deliver:    func(envelope.Envelope) error { t.Error("delivered past a rejected skip"); return nil },
		SaveCursor: func(int64) error { t.Error("saved cursor past a rejected skip"); return nil },
		CaughtUp:   func() (bool, error) { return true, nil },
		Others: func(others map[string]int) error {
			seen = append(seen, others)
			return stale
		},
	}
	if _, progressed, err := consumer.Consume(&wire); !errors.Is(err, stale) || progressed || cursor != 0 {
		t.Fatalf("progressed=%v cursor=%d err=%v", progressed, cursor, err)
	}
	if !reflect.DeepEqual(seen, []map[string]int{{"new-host": 1}}) {
		t.Fatalf("others = %v", seen)
	}
}
