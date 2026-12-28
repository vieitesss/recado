package deliver

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func appendStored(t *testing.T, f *fixture, id, body string) string {
	t.Helper()
	env := f.env(t, "asker", id, envelope.KindMessage, body, nil)
	appended, err := f.st.Append(id, env, false)
	if err != nil {
		t.Fatal(err)
	}
	return appended.Message.Envelope.ID
}

func TestSessionStartedEvent(t *testing.T) {
	t.Run("continuing session keeps state and mailbox", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", os.Getpid(), store.AgentIdle)
		msgID := appendStored(t, f, "worker", "waiting")
		agent, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		h, err := f.svc.started(agent, true, false, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.drained.Stored) != 0 || len(h.drained.Pushed) != 0 {
			t.Fatalf("handover = %d pushed, %d stored; want nothing handed over", len(h.drained.Pushed), len(h.drained.Stored))
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != store.AgentIdle {
			t.Errorf("agent = live %v, state %q; want live idle", got.Live(), got.State)
		}
		if state := f.state(t, "worker", msgID); state != store.StateStored {
			t.Errorf("message state = %q, want stored", state)
		}
		pushes, err := f.fake.Pushes()
		if err != nil {
			t.Fatal(err)
		}
		if len(pushes) != 0 {
			t.Errorf("harness saw %d pushes, want none", len(pushes))
		}
	})

	t.Run("new session registers and drains waiting mail", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", deadPID, store.AgentBusy)
		msgID := appendStored(t, f, "worker", "hello")
		agent := store.Agent{
			ID:       "worker",
			Harness:  "fake",
			Endpoint: "/tmp/worker.sock",
			PID:      os.Getpid(),
			Started:  time.Now().UTC(),
		}
		h, err := f.svc.started(agent, false, false, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.drained.Pushed) != 1 || len(h.drained.Stored) != 0 {
			t.Fatalf("handover = pushed %d, stored %d; want 1 pushed", len(h.drained.Pushed), len(h.drained.Stored))
		}
		if err := h.settle(f.svc); err != nil {
			t.Fatal(err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != "" {
			t.Errorf("agent = live %v, state %q; want live with no recorded state", got.Live(), got.State)
		}
		if state := f.state(t, "worker", msgID); state != store.StateQueued {
			t.Errorf("message state = %q, want queued", state)
		}
		pushes, err := f.fake.Pushes()
		if err != nil {
			t.Fatal(err)
		}
		if len(pushes) != 1 || pushes[0].Body != "hello" {
			t.Errorf("pushes = %+v, want hello once", pushes)
		}
	})
}

func TestTurnBeganEvent(t *testing.T) {
	t.Run("marks the agent busy and queued messages read", func(t *testing.T) {
		f := setup(t, true)
		f.register(t, "worker", os.Getpid(), store.AgentIdle)
		res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hello", nil), nil)
		if err != nil {
			t.Fatal(err)
		}
		agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
		h, err := f.svc.turnBegan(agent, 0, "", nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.drained.Stored) != 0 {
			t.Fatalf("handover stored %d, want none", len(h.drained.Stored))
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != store.AgentBusy {
			t.Errorf("agent = live %v, state %q; want live busy", got.Live(), got.State)
		}
		if state := f.state(t, "worker", res.Message.Envelope.ID); state != store.StateRead {
			t.Errorf("message state = %q, want read", state)
		}
		pushes, err := f.fake.Pushes()
		if err != nil {
			t.Fatal(err)
		}
		if len(pushes) != 1 {
			t.Errorf("harness saw %d pushes, want the one delivery", len(pushes))
		}
	})

	t.Run("registers a missing agent busy after configuring it", func(t *testing.T) {
		f := setup(t, false)
		configured := 0
		agent := store.Agent{
			ID:       "worker",
			Harness:  "fake",
			Endpoint: "/tmp/worker.sock",
			PID:      os.Getpid(),
			Started:  time.Now().UTC(),
		}
		_, err := f.svc.turnBegan(agent, 0, "", nil, false, func(a *store.Agent) error {
			configured++
			a.Endpoint = "/tmp/configured.sock"
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if configured != 1 {
			t.Errorf("configure ran %d times, want once", configured)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != store.AgentBusy || got.Endpoint != "/tmp/configured.sock" {
			t.Errorf("agent = live %v, state %q, endpoint %q; want live busy at the configured endpoint", got.Live(), got.State, got.Endpoint)
		}
	})
}

func TestTurnEndedEvent(t *testing.T) {
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}

	t.Run("drain sets idle and pushes the backlog", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", os.Getpid(), store.AgentBusy)
		msgID := appendStored(t, f, "worker", "hello")
		h, err := f.svc.turnEnded(agent, 0, "", harness.TurnEndDrain, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.drained.Pushed) != 1 || len(h.drained.Stored) != 0 {
			t.Fatalf("handover = pushed %d, stored %d; want 1 pushed", len(h.drained.Pushed), len(h.drained.Stored))
		}
		if err := h.settle(f.svc); err != nil {
			t.Fatal(err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != store.AgentIdle {
			t.Errorf("agent = live %v, state %q; want live idle", got.Live(), got.State)
		}
		if state := f.state(t, "worker", msgID); state != store.StateQueued {
			t.Errorf("message state = %q, want queued", state)
		}
		pushes, err := f.fake.Pushes()
		if err != nil {
			t.Fatal(err)
		}
		if len(pushes) != 1 || pushes[0].Body != "hello" {
			t.Errorf("pushes = %+v, want hello once", pushes)
		}
	})

	t.Run("hold claims the backlog and settle marks it read", func(t *testing.T) {
		f := setup(t, false)
		f.register(t, "worker", os.Getpid(), store.AgentAsking)
		msgID := appendStored(t, f, "worker", "waiting")
		h, err := f.svc.turnEnded(agent, 0, "", harness.TurnEndHold, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.drained.Stored) != 1 || !h.read {
			t.Fatalf("handover = stored %d, read %v; want one claimed message to settle as read", len(h.drained.Stored), h.read)
		}
		if err := h.settle(f.svc); err != nil {
			t.Fatal(err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() || got.State != store.AgentBusy {
			t.Errorf("agent = live %v, state %q; want live busy", got.Live(), got.State)
		}
		if state := f.state(t, "worker", msgID); state != store.StateRead {
			t.Errorf("message state = %q, want read", state)
		}
		pushes, err := f.fake.Pushes()
		if err != nil {
			t.Fatal(err)
		}
		if len(pushes) != 0 {
			t.Errorf("harness saw %d pushes, want none", len(pushes))
		}
	})
}

func TestPromptStateEvent(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	msgID := appendStored(t, f, "worker", "waiting")

	if err := f.svc.changePromptState("worker", "asking", ""); err != nil {
		t.Fatal(err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live() || got.State != store.AgentAsking {
		t.Errorf("after asking: live %v, state %q; want live asking", got.Live(), got.State)
	}
	if state := f.state(t, "worker", msgID); state != store.StateStored {
		t.Errorf("after asking: message state = %q, want stored", state)
	}

	if err := f.svc.changePromptState("worker", "resumed", ""); err != nil {
		t.Fatal(err)
	}
	got, err = f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live() || got.State != store.AgentBusy {
		t.Errorf("after resumed: live %v, state %q; want live busy", got.Live(), got.State)
	}
	if state := f.state(t, "worker", msgID); state != store.StateStored {
		t.Errorf("after resumed: message state = %q, want stored", state)
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 0 {
		t.Errorf("harness saw %d pushes, want none", len(pushes))
	}
}

func TestMessageReadEvent(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	taken, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "taken", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "message-read", MessageID: taken.Message.Envelope.ID}
	if err := f.svc.Hook(agent, plan, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if state := f.state(t, "worker", taken.Message.Envelope.ID); state != store.StateRead {
		t.Errorf("taken message state = %q, want read", state)
	}
	if state := f.state(t, "worker", waiting.Message.Envelope.ID); state != store.StateQueued {
		t.Errorf("waiting message state = %q, want queued: only the named message was taken", state)
	}
}

func TestMessageReadDuringPushStaysRead(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := &gatedHarness{
		Fake:    harness.Fake{Dir: t.TempDir()},
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	f := &fixture{svc: &Service{Store: st, Harnesses: harness.Set{h}}, st: st}
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "taken", nil)
	sent := make(chan error, 1)
	go func() {
		_, err := f.svc.Send(env, nil)
		sent <- err
	}()
	select {
	case <-h.started:
	case <-time.After(30 * time.Second):
		t.Fatal("push did not start")
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "message-read", MessageID: env.ID}
	readDone := make(chan error, 1)
	go func() {
		readDone <- f.svc.Hook(agent, plan, io.Discard, false, writeStored)
	}()
	select {
	case err := <-readDone:
		close(h.release)
		<-sent
		t.Fatalf("message-read returned while the push still held the delivery lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(h.release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	if state := f.state(t, "worker", env.ID); state != store.StateRead {
		t.Errorf("message state after the push settled = %q, want read", state)
	}
}

func TestSessionEndedEvent(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hello", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if state := f.state(t, "worker", res.Message.Envelope.ID); state != store.StateQueued {
		t.Fatalf("before ending: message state = %q, want queued", state)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	if err := f.svc.endSession(agent, "/tmp/worker.sock", os.Getpid()); err != nil {
		t.Fatal(err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Live() || !got.Retired || got.State != store.AgentIdle {
		t.Errorf("agent = live %v, retired %v, state %q; want gone idle", got.Live(), got.Retired, got.State)
	}
	if state := f.state(t, "worker", res.Message.Envelope.ID); state != store.StateStored {
		t.Errorf("message state = %q, want stored", state)
	}
}
