package deliver

import (
	"os"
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
			if _, err := f.svc.Deliver(queued); err != nil {
				t.Fatal(err)
			}
			seen := f.env(t, "asker", "worker", envelope.KindMessage, "seen", nil)
			if _, err := f.svc.Deliver(seen); err != nil {
				t.Fatal(err)
			}
			if err := f.st.MarkRead("worker", []string{seen.ID}); err != nil {
				t.Fatal(err)
			}
			if err := f.st.SetState("worker", store.AgentBusy); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Deliver(f.env(t, "asker", "worker", envelope.KindMessage, "second", nil)); err != nil {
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
