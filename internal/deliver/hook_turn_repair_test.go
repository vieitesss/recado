package deliver

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func TestHookTurnRepairKeepsALiveProcessThatRegisteredMeanwhile(t *testing.T) {
	f := setup(t, false)
	const hookPID = deadPID + 1
	otherPID := os.Getpid()
	f.register(t, "worker", deadPID, store.AgentBusy)
	waiting := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
	configureRan := false
	plan := harness.HookPlan{
		Event:   "turn-start",
		Process: hookPID,
		Configure: func(*store.Agent) error {
			configureRan = true
			other := store.Agent{
				ID:       "worker",
				Harness:  "fake",
				Endpoint: "/tmp/other.sock",
				PID:      otherPID,
			}
			if err := f.svc.Hook(other, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
				return err
			}
			_, err := f.st.Append("worker", waiting, true)
			return err
		},
	}
	hook := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/hook.sock", PID: hookPID}
	if err := f.svc.Hook(hook, plan, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if !configureRan {
		t.Fatal("Configure was not called")
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.PID != otherPID || got.Endpoint != "/tmp/other.sock" {
		t.Errorf("entry = %+v, want the other live process and its endpoint", got)
	}
	if state := f.state(t, "worker", waiting.ID); state != store.StateQueued {
		t.Errorf("message state = %q, want queued for the live process", state)
	}
}

func TestHookTurnRepairRetiresTheOldSessionOfAOneSessionProcess(t *testing.T) {
	f := setup(t, false)
	f.fake.Single = true
	pid := os.Getpid()
	f.register(t, "a2", pid, store.AgentBusy)
	f.register(t, "a1", deadPID, store.AgentBusy)
	plan := harness.HookPlan{Event: "turn-start", Process: pid}
	hook := store.Agent{ID: "a1", Harness: "fake", PID: pid}
	if err := f.svc.Hook(hook, plan, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	old, err := f.st.Lookup("a2")
	if err != nil {
		t.Fatal(err)
	}
	if !old.Retired {
		t.Errorf("a2 entry = %+v, want retired after a1 repaired in the same process", old)
	}
}

func TestHookTurnRepairReplacesADamagedEntry(t *testing.T) {
	f := setup(t, false)
	pid := os.Getpid()
	f.register(t, "worker", pid, store.AgentBusy)
	waiting := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
	if _, err := f.st.Append("worker", waiting, true); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(f.st.Root(), "agents", "worker.json")
	if err := os.WriteFile(entry, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := harness.HookPlan{Event: "turn-start", Process: pid}
	hook := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/repaired.sock", PID: pid}
	if err := f.svc.Hook(hook, plan, io.Discard, false, writeStored); err != nil {
		t.Fatalf("Hook over damaged entry = %v, want nil", err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.PID != pid || got.Endpoint != "/tmp/repaired.sock" || got.State != store.AgentBusy {
		t.Errorf("entry = %+v, want the repaired busy session", got)
	}
	if state := f.state(t, "worker", waiting.ID); state != store.StateStored {
		t.Errorf("message state = %q, want stored after the damaged entry was replaced", state)
	}
}

func TestHookTurnStartRepairRegistersBusy(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, store.AgentBusy)
	pid := os.Getpid()
	var configured *store.Agent
	plan := harness.HookPlan{
		Event:   "turn-start",
		Process: pid,
		Configure: func(agent *store.Agent) error {
			agent.State = store.AgentIdle
			configured = agent
			return nil
		},
	}
	hook := store.Agent{ID: "worker", Harness: "fake", PID: pid}
	if err := f.svc.Hook(hook, plan, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if configured == nil {
		t.Fatal("Configure was not called")
	}
	if configured.State != store.AgentBusy {
		t.Errorf("state registered by turn-start repair = %q, want busy", configured.State)
	}
}
