package deliver

import (
	"bytes"
	"errors"
	"io"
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

func TestSessionStartHandsOverQueuedMessagesOfAnotherProcess(t *testing.T) {
	cases := []struct {
		name  string
		pid   int
		proc  string
		keep  bool
		again bool
	}{
		{name: "another pid", pid: os.Getppid(), again: true},
		{name: "reused pid", pid: os.Getpid(), proc: "an-earlier-process", again: true},
		{name: "reused pid without proc_start", pid: os.Getpid(), again: true},
		{name: "same process", pid: os.Getpid()},
		{name: "compaction", pid: os.Getpid(), keep: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t, false)
			f.register(t, "worker", os.Getpid(), store.AgentIdle)
			queued := f.env(t, "asker", "worker", envelope.KindMessage, "first", nil)
			if _, err := f.svc.Send(queued, nil); err != nil {
				t.Fatal(err)
			}
			seen := f.env(t, "asker", "worker", envelope.KindMessage, "seen", nil)
			if _, err := f.svc.Send(seen, nil); err != nil {
				t.Fatal(err)
			}
			if err := f.st.MarkRead("worker", []string{seen.ID}); err != nil {
				t.Fatal(err)
			}
			if err := f.st.SetState("worker", store.AgentBusy); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "second", nil), nil); err != nil {
				t.Fatal(err)
			}

			// The entry as the earlier process left it.
			old, err := f.st.Lookup("worker")
			if err != nil {
				t.Fatal(err)
			}
			switch c.name {
			case "reused pid":
				old.ProcStart = c.proc
			case "reused pid without proc_start":
				old.ProcStart = ""
				old.Started = time.Unix(0, 0).UTC()
			}
			if err := f.st.Rewrite(old); err != nil {
				t.Fatal(err)
			}

			next := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/worker.sock", PID: c.pid, Started: time.Now().UTC()}
			var out strings.Builder
			texts, err := f.fake.Texts()
			if err != nil {
				t.Fatal(err)
			}
			before := len(texts)
			plan := harness.HookPlan{Event: "session-start", KeepSession: c.keep}
			if err := f.svc.Hook(next, plan, &out, false, writeStored); err != nil {
				t.Fatal(err)
			}
			// "second" was never pushed to the busy agent, so it is stored and
			// any session start but a compaction hands it over.
			want := []string{"second"}
			switch {
			case c.again:
				want = []string{"first", "second"}
			case c.keep:
				want = nil
			}
			texts, err = f.fake.Texts()
			if err != nil {
				t.Fatal(err)
			}
			got := texts[before:]
			if len(got) != len(want) {
				t.Fatalf("handed over %q, want %q", got, want)
			}
			for i := range want {
				if !strings.Contains(got[i], want[i]) {
					t.Errorf("push %d = %q, want %q", i, got[i], want[i])
				}
			}
			if got := f.state(t, "worker", queued.ID); got != store.StateQueued {
				t.Errorf("first = %s before the turn, want queued", got)
			}
			if got := f.state(t, "worker", seen.ID); got != store.StateRead {
				t.Errorf("seen = %s, want read", got)
			}
			if err := f.svc.Hook(next, harness.HookPlan{Event: "turn-start"}, &out, false, writeStored); err != nil {
				t.Fatal(err)
			}
			if got := f.state(t, "worker", queued.ID); got != store.StateRead {
				t.Errorf("first = %s after the turn, want read", got)
			}
		})
	}
}

// A release that fails leaves the entry naming the earlier process, so the next
// start sees the replacement again and releases what was queued for it.
func TestSessionStartKeepsTheOldEntryWhenReleasingQueuedFails(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	queued := f.env(t, "asker", "worker", envelope.KindMessage, "first", nil)
	if _, err := f.svc.Send(queued, nil); err != nil {
		t.Fatal(err)
	}
	old, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	receipts := filepath.Join(f.st.Root(), "mail", "worker", "receipts.jsonl")
	good, err := os.ReadFile(receipts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receipts, append(slices.Clone(good), "{broken\n"...), store.FileMode); err != nil {
		t.Fatal(err)
	}

	next := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/next.sock", PID: os.Getppid(), Started: time.Now().UTC()}
	plan := harness.HookPlan{Event: "session-start"}
	var out strings.Builder
	if err := f.svc.Hook(next, plan, &out, false, writeStored); err == nil || !strings.Contains(err.Error(), "receipts line") {
		t.Fatalf("session start over corrupt receipts = %v, want the receipts error", err)
	}
	if got, err := f.st.Lookup("worker"); err != nil || got != old {
		t.Errorf("entry = %+v, %v; want the old one %+v", got, err, old)
	}

	if err := os.WriteFile(receipts, good, store.FileMode); err != nil {
		t.Fatal(err)
	}
	before, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Hook(next, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	if got := texts[len(before):]; len(got) != 1 || !strings.Contains(got[0], "first") {
		t.Errorf("next session start handed over %q, want the message queued for the earlier process", got)
	}
}

func TestSessionStartReplacesADamagedEntryAndReleasesItsQueuedMail(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	old, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	old.Model = "old-model"
	old.LaunchedBy = "old-launcher"
	if err := f.st.Rewrite(old); err != nil {
		t.Fatal(err)
	}
	queued, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", queued.Message.Envelope.ID); got != store.StateQueued {
		t.Fatalf("state before damage = %s, want queued", got)
	}
	if err := os.WriteFile(filepath.Join(f.st.Root(), "agents", "worker.json"), []byte("{"), store.FileMode); err != nil {
		t.Fatal(err)
	}

	next := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/next.sock", PID: os.Getpid(), Started: time.Now().UTC()}
	plan := harness.HookPlan{Event: "session-start", KeepSession: true}
	var out bytes.Buffer
	if err := f.svc.Hook(next, plan, &out, false, writeStored); err != nil {
		t.Fatalf("session start over damaged entry: %v", err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Endpoint != "/tmp/next.sock" || got.PID != next.PID || got.Model != "" || got.LaunchedBy != "" || got.State != "" {
		t.Errorf("entry = %+v, want a fresh entry as for an unknown agent", got)
	}
	held, err := f.st.Resolve("worker", queued.Message.Envelope.ID)
	if err != nil {
		t.Fatalf("mailbox lost the queued message: %v", err)
	}
	if held.State != store.StateStored {
		t.Errorf("message state after replacing the entry = %s, want stored", held.State)
	}
}

// A release that fails keeps a damaged entry, so the next start sees the
// damaged entry again and replaces it only once the release works.
func TestSessionStartKeepsDamagedEntryWhenReleasingQueuedFails(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	queued, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "first", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", queued.Message.Envelope.ID); got != store.StateQueued {
		t.Fatalf("state before damage = %s, want queued", got)
	}
	if err := os.WriteFile(filepath.Join(f.st.Root(), "agents", "worker.json"), []byte("{"), store.FileMode); err != nil {
		t.Fatal(err)
	}
	var damaged *store.DamagedError
	if _, err := f.st.Lookup("worker"); !errors.As(err, &damaged) {
		t.Fatalf("Lookup before session start = %v, want a DamagedError", err)
	}
	receipts := filepath.Join(f.st.Root(), "mail", "worker", "receipts.jsonl")
	good, err := os.ReadFile(receipts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receipts, append(slices.Clone(good), "{broken\n"...), store.FileMode); err != nil {
		t.Fatal(err)
	}

	next := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/next.sock", PID: os.Getpid(), Started: time.Now().UTC()}
	plan := harness.HookPlan{Event: "session-start", KeepSession: true}
	var out strings.Builder
	if err := f.svc.Hook(next, plan, &out, false, writeStored); err == nil || !strings.Contains(err.Error(), "receipts line") {
		t.Fatalf("session start over damaged entry with corrupt receipts = %v, want the receipts error", err)
	}
	var kept *store.DamagedError
	if _, err := f.st.Lookup("worker"); !errors.As(err, &kept) {
		t.Fatalf("entry after failed release = %v, want the damaged entry kept", err)
	}

	if err := os.WriteFile(receipts, good, store.FileMode); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Hook(next, plan, &out, false, writeStored); err != nil {
		t.Fatalf("session start after repairing receipts: %v", err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Endpoint != "/tmp/next.sock" || got.PID != next.PID {
		t.Errorf("entry = %+v, want the fresh session", got)
	}
	held, err := f.st.Resolve("worker", queued.Message.Envelope.ID)
	if err != nil {
		t.Fatalf("mailbox lost the queued message: %v", err)
	}
	if held.State != store.StateStored {
		t.Errorf("message state after replacing the damaged entry = %s, want stored", held.State)
	}
}

func TestTurnStartReplacesADamagedEntryAndReleasesItsQueuedMail(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	queued, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.state(t, "worker", queued.Message.Envelope.ID); got != store.StateQueued {
		t.Fatalf("state before damage = %s, want queued", got)
	}
	if err := os.WriteFile(filepath.Join(f.st.Root(), "agents", "worker.json"), []byte("{"), store.FileMode); err != nil {
		t.Fatal(err)
	}

	next := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/turn.sock", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "turn-start"}
	if err := f.svc.Hook(next, plan, io.Discard, false, writeStored); err != nil {
		t.Fatalf("turn-start over damaged entry: %v", err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Endpoint != "/tmp/turn.sock" || got.State != store.AgentBusy {
		t.Errorf("entry = %+v, want a fresh busy entry", got)
	}
	held, err := f.st.Resolve("worker", queued.Message.Envelope.ID)
	if err != nil {
		t.Fatalf("mailbox lost the queued message: %v", err)
	}
	if held.State != store.StateStored {
		t.Errorf("message state after replacing the entry = %s, want stored", held.State)
	}
}
