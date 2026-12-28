package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func lateMessage(t *testing.T, sent time.Time) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local("asker"), addr.Local("worker"), envelope.KindMessage, "hello", map[string]string{"item": "late"})
	if err != nil {
		t.Fatal(err)
	}
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.TS = sent
	return env
}

func TestInboxNotesALateMessageWithoutChangingStoredStateOrJSONShape(t *testing.T) {
	a, _ := newTestApp(t, false)
	st, err := store.Open(a.Root)
	if err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return sent.Add(3 * 24 * time.Hour) }
	env := lateMessage(t, sent)
	if _, err := st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(st.MailboxPath("worker"))
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("RECADO_ADDR", "worker")
	raw := mustExec(t, a, "", "inbox", "--peek", "--json")
	var shaped struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(raw), &shaped); err != nil {
		t.Fatal(err)
	}
	if len(shaped.Messages) != 1 {
		t.Fatalf("inbox --json = %s, want one message", raw)
	}
	if len(shaped.Messages[0]) != 5 {
		t.Errorf("inbox message fields = %v, want id, short, state, text, envelope", shaped.Messages[0])
	}
	for _, key := range []string{"id", "short", "state", "text", "envelope"} {
		if _, ok := shaped.Messages[0][key]; !ok {
			t.Errorf("inbox message missing %q: %v", key, shaped.Messages[0])
		}
	}
	want := "[recado] from asker · message · item=late · sent 3 days ago (id v6t7)\nhello"
	if got := shaped.Messages[0]["text"]; got != want {
		t.Errorf("inbox text = %q, want %q", got, want)
	}
	var typed struct {
		Messages []message `json:"messages"`
	}
	if err := json.Unmarshal([]byte(raw), &typed); err != nil {
		t.Fatal(err)
	}
	if len(typed.Messages) != 1 || !typed.Messages[0].Envelope.TS.Equal(sent) ||
		typed.Messages[0].Envelope.Meta["item"] != "late" || typed.Messages[0].Envelope.Body != "hello" {
		t.Errorf("stored envelope changed in inbox = %+v", typed.Messages)
	}

	text := mustExec(t, a, "", "inbox", "--peek")
	if text != want+"\n" {
		t.Errorf("inbox = %q, want %q", text, want+"\n")
	}
	after, err := os.ReadFile(st.MailboxPath("worker"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("inbox --peek changed the mailbox: before %s, after %s", before, after)
	}
}

func TestHookStandardOutputNotesALateMessage(t *testing.T) {
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	msg := store.Message{
		Envelope: lateMessage(t, sent),
		Short:    "5v6t7",
		State:    store.StateQueued,
	}
	var out bytes.Buffer
	if err := printDrainedAt(&out, nil, []store.Message{msg}, false, sent.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	want := "[recado] from asker · message · item=late · sent 2 hours ago (id 5v6t7)\nhello\n"
	if got := out.String(); got != want {
		t.Errorf("hook standard output = %q, want %q", got, want)
	}
}

func TestHookUsesInjectedClockForLateMessages(t *testing.T) {
	sent := time.Date(2000, 1, 1, 12, 0, 0, 0, time.UTC)
	now := sent.Add(3 * 24 * time.Hour)
	const want = "[recado] from asker · message · item=late · sent 3 days ago (id v6t7)\nhello"

	t.Run("session-start standard output", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		a.now = func() time.Time { return now }
		t.Setenv("RECADO_PID", strconv.Itoa(deadPID))
		t.Setenv("RECADO_ADDR", "worker")
		st, err := store.Open(a.Root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append("worker", lateMessage(t, sent), false); err != nil {
			t.Fatal(err)
		}
		if out := mustExec(t, a, "", "hook", "fake", "session-start"); out != want+"\n" {
			t.Errorf("session-start output = %q, want %q", out, want+"\n")
		}
	})

	t.Run("turn-end stop decision", func(t *testing.T) {
		a, _ := newTestApp(t, false)
		a.now = func() time.Time { return now }
		t.Setenv("RECADO_PID", strconv.Itoa(deadPID))
		t.Setenv("RECADO_ADDR", "worker")
		startSession(t, a, "worker")
		st, err := store.Open(a.Root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append("worker", lateMessage(t, sent), false); err != nil {
			t.Fatal(err)
		}
		decision := decode[stopDecision](t, mustExec(t, a, "", "hook", "fake", "turn-end", "--hold"))
		if decision.Decision != "block" || decision.Reason != want {
			t.Errorf("stop decision = %+v, want block with %q", decision, want)
		}
	})
}
