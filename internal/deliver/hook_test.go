package deliver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

type failedHookWriter struct{ err error }

func (w failedHookWriter) Write([]byte) (int, error) { return 0, w.err }

type partialHookWriter struct {
	bytes.Buffer
	err error
}

func (w *partialHookWriter) Write(p []byte) (int, error) {
	if w.Len() > 0 {
		return 0, w.err
	}
	return w.Buffer.Write(p)
}

func writeStored(w io.Writer, _ []store.Message, stored []store.Message, _ bool) error {
	for _, msg := range stored {
		if _, err := fmt.Fprintln(w, msg.Envelope.Body); err != nil {
			return err
		}
	}
	return nil
}

func TestHookRejectsUnknownEvent(t *testing.T) {
	f := setup(t, false)
	err := f.svc.Hook(store.Agent{ID: "worker"}, harness.HookPlan{Event: "unexpected"}, io.Discard, false, writeStored)
	var unknown UnknownHookEvent
	if !errors.As(err, &unknown) || unknown != "unexpected" || err.Error() != `unknown hook event "unexpected": want session-start, turn-start, turn-end, message-read, asking or resumed` {
		t.Fatalf("unknown event error = %v", err)
	}
	if _, err := f.st.Lookup("worker"); !errors.Is(err, store.ErrUnknownAgent) {
		t.Fatalf("unknown event registered an agent: %v", err)
	}
}

func TestHookAdapterOutputFailureRetriesHeldMessages(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	msg, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	outputErr := errors.New("stdout closed")
	if err := f.svc.Hook(agent, plan, failedHookWriter{outputErr}, false, writeStored); !errors.Is(err, outputErr) {
		t.Fatalf("failed hold = %v, want output error", err)
	}
	if got := f.state(t, "worker", msg.Message.Envelope.ID); got != store.StateStored {
		t.Fatalf("state after failed hold = %q, want stored", got)
	}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "waiting") {
		t.Fatalf("retry response = %q, want waiting message", out.String())
	}
	if got := f.state(t, "worker", msg.Message.Envelope.ID); got != store.StateRead {
		t.Fatalf("state after retry = %q, want read: the successful response handed the message over", got)
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none", pushes, err)
	}
}

func TestHookPushFailureAndOutputFailurePreserveBacklogOrder(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	var ids []string
	for _, body := range []string{"first", "second", "third"} {
		msg, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, body, nil), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, msg.Message.Envelope.ID)
	}
	f.fake.FailAfter = 2
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "turn-end"}
	writePushed := func(w io.Writer, pushed, _ []store.Message, _ bool) error {
		for _, msg := range pushed {
			if _, err := fmt.Fprintln(w, msg.Envelope.Body); err != nil {
				return err
			}
		}
		return nil
	}
	outputErr := errors.New("stdout closed")
	if err := f.svc.Hook(agent, plan, failedHookWriter{outputErr}, false, writePushed); !errors.Is(err, outputErr) {
		t.Fatalf("failed hook = %v, want output error", err)
	}
	for i, want := range []store.MessageState{store.StateQueued, store.StateStored, store.StateStored} {
		if got := f.state(t, "worker", ids[i]); got != want {
			t.Errorf("state[%d] = %q, want %q", i, got, want)
		}
	}

	f.fake.FailAfter = 0
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writePushed); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "second\nthird\n" {
		t.Fatalf("retry report = %q, want the remaining messages in order", got)
	}
	pushes, err := f.fake.Pushes()
	if err != nil || len(pushes) != 3 || pushes[0].Body != "first" || pushes[1].Body != "second" || pushes[2].Body != "third" {
		t.Fatalf("pushes = %+v, %v; want each message once in order", pushes, err)
	}
}

func TestHookDoesNotHoldDeliveryLockDuringResponse(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	if _, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "first", nil), nil); err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	started, resume := make(chan struct{}), make(chan struct{})
	plan := harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndHold}
	blocking := func(io.Writer, []store.Message, []store.Message, bool) error {
		close(started)
		<-resume
		return nil
	}
	hookDone := make(chan error, 1)
	go func() { hookDone <- f.svc.Hook(agent, plan, io.Discard, false, blocking) }()
	select {
	case <-started:
	case err := <-hookDone:
		t.Fatalf("hook returned before writing its response: %v", err)
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("hook did not start writing its response")
	}

	env := f.env(t, "asker", "worker", envelope.KindMessage, "second", nil)
	delivered := make(chan error, 1)
	go func() { _, err := f.svc.Send(env, nil); delivered <- err }()
	select {
	case err := <-delivered:
		close(resume)
		if hookErr := <-hookDone; err != nil || hookErr != nil {
			t.Fatalf("deliver = %v, hook = %v", err, hookErr)
		}
	case <-time.After(3 * time.Second):
		close(resume)
		<-hookDone
		<-delivered
		t.Fatal("delivery waited for response output")
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("new message state = %q, want stored during the held turn", got)
	}
}

func TestHookTurnStartMarksHeldMessagesReadAndUsesAdapterResponse(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	msg, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	hold := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	if err := f.svc.Hook(agent, hold, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}

	plan := harness.HookPlan{Event: "turn-start", Response: harness.HookResponse{NonStop: "{}"}}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, true, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "{}\n" {
		t.Fatalf("turn-start response = %q", got)
	}
	if got := f.state(t, "worker", msg.Message.Envelope.ID); got != store.StateRead {
		t.Fatalf("state after turn-start = %q, want read", got)
	}
	registered, err := f.st.Lookup("worker")
	if err != nil || registered.State != store.AgentBusy {
		t.Fatalf("agent after turn-start = %+v, %v; want busy", registered, err)
	}

	out.Reset()
	plan.Response = harness.HookResponse{}
	standard := func(w io.Writer, pushed, stored []store.Message, json bool) error {
		_, err := fmt.Fprintf(w, "standard pushed=%d stored=%d json=%t\n", len(pushed), len(stored), json)
		return err
	}
	if err := f.svc.Hook(agent, plan, &out, true, standard); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "standard pushed=0 stored=0 json=true\n" {
		t.Fatalf("default turn-start = %q, want the standard response with nothing drained", got)
	}
}

func TestHookHoldHandsOverBacklogWithoutPushing(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	var ids []string
	for _, body := range []string{"first", "second"} {
		msg, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, body, nil), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, msg.Message.Envelope.ID)
	}

	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.DefaultHook(harness.HookRequest{Event: "turn-end", Hold: true})
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Decision != "block" || !strings.Contains(response.Reason, "first") || !strings.Contains(response.Reason, "second") || strings.Index(response.Reason, "first") > strings.Index(response.Reason, "second") {
		t.Fatalf("hold response = %+v, want both messages in order", response)
	}
	for _, id := range ids {
		if got := f.state(t, "worker", id); got != store.StateRead {
			t.Errorf("state after hold = %q, want read: the response handed the messages over", got)
		}
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none", pushes, err)
	}
	registered, err := f.st.Lookup("worker")
	if err != nil || registered.State != store.AgentBusy {
		t.Fatalf("agent after hold = %+v, %v; want busy", registered, err)
	}

	out.Reset()
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	registered, err = f.st.Lookup("worker")
	if err != nil || registered.State != store.AgentIdle || out.Len() != 0 {
		t.Fatalf("empty hold = %q, agent %+v, %v; want silent and idle", out.String(), registered, err)
	}
}

func TestHookHoldEndsAskingAsBusyForCodexAndClaudeCode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		h        harness.Harness
		id       string
		session  string
		endpoint string
	}{
		{"codex", &harness.Codex{Home: t.TempDir()}, "76713fa4", "01a22336-0000-7000-8000-969a76713fa4", "01a22336-0000-7000-8000-969a76713fa4"},
		{"claude", &harness.Claude{Home: t.TempDir()}, "aaaa1111", "aaaa1111-0000-7000-8000-000000000000", "aaaa1111-0000-7000-8000-000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			svc := &Service{Store: st, Harnesses: harness.Set{tc.h}}
			if err := st.Register(store.Agent{
				ID:       tc.id,
				Harness:  tc.h.Name(),
				Endpoint: tc.endpoint,
				PID:      os.Getpid(),
				Started:  time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.SetState(tc.id, store.AgentAsking); err != nil {
				t.Fatal(err)
			}
			env, err := envelope.New(addr.Local("asker"), addr.Local(tc.id), envelope.KindMessage, "waiting", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Append(tc.id, env, false); err != nil {
				t.Fatal(err)
			}
			hooks, ok := tc.h.(harness.Hooks)
			if !ok {
				t.Fatalf("%s does not prepare hooks", tc.name)
			}
			plan, err := hooks.PrepareHook(harness.HookRequest{
				Event: "turn-end",
				Hold:  true,
				Input: strings.NewReader(`{"session_id":"` + tc.session + `"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			// Keep the hook in this process so the test never treats itself as a
			// replaced session.
			plan.Process = os.Getpid()
			agent := store.Agent{ID: tc.id, Harness: tc.h.Name(), PID: os.Getpid()}
			var out bytes.Buffer
			if err := svc.Hook(agent, plan, &out, false, writeStored); err != nil {
				t.Fatal(err)
			}
			registered, err := st.Lookup(tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if registered.State != store.AgentBusy {
				t.Fatalf("state after hold = %q, want busy", registered.State)
			}
			msg, err := st.Resolve(tc.id, env.ID)
			if err != nil {
				t.Fatal(err)
			}
			if msg.State != store.StateRead {
				t.Fatalf("message state after hold = %q, want read", msg.State)
			}
			if !strings.Contains(out.String(), "waiting") {
				t.Fatalf("hold output = %q, want the waiting message", out.String())
			}
		})
	}
}

func TestHookHoldLeavesWaitingMessageWhenTheStateWriteFails(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentAsking)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
	if _, err := f.st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	f.st.Fsync = func(*os.File) error { return errors.New("sync failed") }
	t.Cleanup(func() { f.st.Fsync = nil })
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndHold}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err == nil {
		t.Fatal("hold succeeded with the state write failing")
	}
	if out.Len() != 0 {
		t.Fatalf("failed hold wrote %q, want nothing", out.String())
	}
	if got := f.state(t, "worker", env.ID); got != store.StateStored {
		t.Fatalf("message state after failed hold = %q, want stored", got)
	}
	claimable, err := f.st.Mailbox("worker", store.MailboxOptions{ClaimableOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimable) != 1 || claimable[0].Envelope.ID != env.ID {
		t.Fatalf("claimable after failed hold = %+v, want the waiting message", claimable)
	}
	registered, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if registered.State != store.AgentAsking {
		t.Fatalf("state after failed hold = %q, want asking", registered.State)
	}
}

func TestHookHoldDoesNotRewriteABusyAgent(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	before, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	env := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
	if _, err := f.st.Append("worker", env, false); err != nil {
		t.Fatal(err)
	}
	f.st.Fsync = func(*os.File) error { return errors.New("unexpected state write") }
	t.Cleanup(func() { f.st.Fsync = nil })
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndHold}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	after, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if after.State != store.AgentBusy || after.StateTS != before.StateTS {
		t.Fatalf("busy agent after hold = %s at %s, want busy at %s", after.State, after.StateTS, before.StateTS)
	}
	if got := f.state(t, "worker", env.ID); got != store.StateRead {
		t.Fatalf("message state after hold = %q, want read", got)
	}
	if !strings.Contains(out.String(), "waiting") {
		t.Fatalf("hold output = %q, want the waiting message", out.String())
	}
}

func TestHookHoldWithoutWaitingStillEndsIdle(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentAsking)
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	plan := harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndHold}
	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	registered, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if registered.State != store.AgentIdle || out.Len() != 0 {
		t.Fatalf("empty hold = %q, agent %+v, %v; want silent and idle", out.String(), registered, err)
	}
}

func TestHookInterruptedTurnKeepsTheSessionBusy(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	waiting := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
	if _, err := f.st.Append("worker", waiting, false); err != nil {
		t.Fatal(err)
	}

	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndBusy}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	registered, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if registered.State != store.AgentBusy {
		t.Fatalf("state after an interrupted turn = %q, want %q: the harness parks a pushed message until the next human turn", registered.State, store.AgentBusy)
	}
	if got := f.state(t, "worker", waiting.ID); got != store.StateStored {
		t.Fatalf("message after an interrupted turn = %q, want %q", got, store.StateStored)
	}

	sent, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "after the interrupt", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if sent.Pushed {
		t.Error("the message was reported pushed, though the interrupted session takes no turn until the human types again")
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none while the session is busy", pushes, err)
	}

	var out bytes.Buffer
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndHold}, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "waiting\nafter the interrupt\n" {
		t.Fatalf("hold output = %q, want both messages in order", got)
	}
	for _, id := range []string{waiting.ID, sent.Message.Envelope.ID} {
		if got := f.state(t, "worker", id); got != store.StateRead {
			t.Errorf("%s state after hold = %q, want %q", id, got, store.StateRead)
		}
	}
}

func TestHookEveryTurnEndValue(t *testing.T) {
	standard := func(w io.Writer, pushed, stored []store.Message, _ bool) error {
		_, err := fmt.Fprintf(w, "pushed=%d stored=%d\n", len(pushed), len(stored))
		return err
	}
	block := harness.HookResponse{StopDecision: "block"}
	for _, tc := range []struct {
		name     string
		turnEnd  harness.TurnEnd
		response harness.HookResponse
		from     store.AgentState
		state    store.AgentState
		message  store.MessageState
		pushes   int
		out      string
	}{
		{name: "drain and push", turnEnd: harness.TurnEndDrain, from: store.AgentBusy, state: store.AgentIdle, message: store.StateQueued, pushes: 1, out: "pushed=1 stored=0\n"},
		{name: "hold", turnEnd: harness.TurnEndHold, from: store.AgentBusy, state: store.AgentBusy, message: store.StateRead, out: "pushed=0 stored=1\n"},
		{name: "stay busy", turnEnd: harness.TurnEndBusy, from: store.AgentIdle, state: store.AgentBusy, message: store.StateStored, out: "pushed=0 stored=0\n"},
		{name: "idle without draining", turnEnd: harness.TurnEndIdle, from: store.AgentBusy, state: store.AgentIdle, message: store.StateStored, out: "pushed=0 stored=0\n"},
		// Claude Code's failed turn: --hold asked for a decision, and nothing
		// is handed over.
		{name: "idle with a stop decision", turnEnd: harness.TurnEndIdle, response: block, from: store.AgentBusy, state: store.AgentIdle, message: store.StateStored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, false)
			f.register(t, "worker", os.Getpid(), tc.from)
			waiting := f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil)
			if _, err := f.st.Append("worker", waiting, false); err != nil {
				t.Fatal(err)
			}

			agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
			plan := harness.HookPlan{Event: "turn-end", TurnEnd: tc.turnEnd, Response: tc.response}
			var out bytes.Buffer
			if err := f.svc.Hook(agent, plan, &out, true, standard); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tc.out {
				t.Errorf("output = %q, want %q", got, tc.out)
			}
			registered, err := f.st.Lookup("worker")
			if err != nil || registered.State != tc.state {
				t.Errorf("agent = %+v, %v; want %s", registered, err, tc.state)
			}
			if got := f.state(t, "worker", waiting.ID); got != tc.message {
				t.Errorf("message = %q, want %q", got, tc.message)
			}
			if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != tc.pushes {
				t.Errorf("pushes = %+v, %v; want %d", pushes, err, tc.pushes)
			}
		})
	}
}

func TestHookSessionStartKeepsUnpushableBacklog(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, store.AgentBusy)
	msg, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}

	agent := store.Agent{ID: "worker", Harness: "fake", PID: deadPID}
	var out bytes.Buffer
	plan := harness.HookPlan{Event: "session-start", KeepStored: true}
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("session-start output = %q, want no stored messages", out.String())
	}
	if got := f.state(t, "worker", msg.Message.Envelope.ID); got != store.StateStored {
		t.Fatalf("state after session-start = %q, want stored", got)
	}

	plan.KeepStored = false
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "waiting\n" {
		t.Fatalf("later hook output = %q, want waiting message", got)
	}
}

func TestHookOutputFailureReleasesClaimsForRetry(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, store.AgentBusy)
	first, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "first", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "second", nil), nil)
	if err != nil {
		t.Fatal(err)
	}

	agent := store.Agent{ID: "worker", Harness: "fake", PID: deadPID}
	plan := harness.HookPlan{Event: "session-start"}
	outputErr := errors.New("stdout closed")
	partial := &partialHookWriter{err: outputErr}
	if err := f.svc.Hook(agent, plan, partial, false, writeStored); !errors.Is(err, outputErr) {
		t.Fatalf("failed hook = %v, want output error", err)
	}
	if got := partial.String(); got != "first\n" {
		t.Fatalf("partial output = %q, want first message before failure", got)
	}
	for _, msg := range []store.Message{first.Message, second.Message} {
		if got := f.state(t, "worker", msg.Envelope.ID); got != store.StateStored {
			t.Errorf("state after failed output = %q, want stored", got)
		}
	}

	var out bytes.Buffer
	if err := f.svc.Hook(agent, plan, &out, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "first\nsecond\n" {
		t.Fatalf("retry output = %q, want both messages in order", got)
	}
	for _, msg := range []store.Message{first.Message, second.Message} {
		if got := f.state(t, "worker", msg.Envelope.ID); got != store.StateQueued {
			t.Errorf("state after retry = %q, want queued", got)
		}
	}
}

func TestHookSessionStartRetiresTheOldIDsOfAOneSessionProcess(t *testing.T) {
	f := setup(t, false)
	f.fake.Single = true
	start := func(id string) {
		t.Helper()
		agent := store.Agent{ID: id, Harness: "fake", PID: os.Getpid()}
		if err := f.svc.Hook(agent, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
	}
	start("old-1")
	start("old-2")
	start("new")

	for _, id := range []string{"old-1", "old-2"} {
		a, err := f.st.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		if a.Live() {
			t.Errorf("%s stayed live after a new id started in the same process", id)
		}
	}
	a, err := f.st.Lookup("new")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Live() {
		t.Error("the session that just started is not live")
	}
}

func TestHookSessionStartKeepsTheIDsOfAProcessThatServesSeveralSessions(t *testing.T) {
	f := setup(t, false)
	f.fake.Single = false
	start := func(id string) {
		t.Helper()
		agent := store.Agent{ID: id, Harness: "fake", PID: os.Getpid()}
		if err := f.svc.Hook(agent, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
	}
	start("first")
	start("second")

	for _, id := range []string{"first", "second"} {
		a, err := f.st.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		if !a.Live() {
			t.Errorf("%s was retired, though this harness serves several sessions per process", id)
		}
	}
}

func TestCodexSessionsShareTheAppServerPIDWithoutRetiringEachOther(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	codex := &harness.Codex{Home: t.TempDir()}
	svc := &Service{Store: st, Harnesses: harness.Set{codex}}
	start := func(thread string) {
		t.Helper()
		plan, err := codex.PrepareHook(harness.HookRequest{
			Event: "session-start",
			Store: true,
			Input: strings.NewReader(`{"session_id":"` + thread + `","cwd":"/tmp/one-project"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Hook(store.Agent{ID: plan.AgentID, Harness: "codex"}, plan, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
	}
	start("01a2231d-2d78-7922-9df2-27c155547f35")
	start("01a2231d-b7a5-75c2-bc9e-e34da12e2b17")

	first, err := st.Lookup("55547f35")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.Lookup("a12e2b17")
	if err != nil {
		t.Fatal(err)
	}
	if first.PID != second.PID {
		t.Fatalf("pids = %d and %d, want one shared app-server pid: the two sessions are not sharing", first.PID, second.PID)
	}
	for _, a := range []store.Agent{first, second} {
		if !a.Live() {
			t.Errorf("%s was retired by the other session's start, though both hooks share the app-server pid", a.ID)
		}
	}
}

func TestDeliverDoesNotPushToARetiredID(t *testing.T) {
	f := setup(t, true)
	f.fake.Single = true
	for _, id := range []string{"old", "new"} {
		agent := store.Agent{ID: id, Harness: "fake", PID: os.Getpid()}
		if err := f.svc.Hook(agent, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
	}

	msg, err := f.svc.Send(f.env(t, "asker", "old", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Pushed {
		t.Error("a message to a retired id was pushed")
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %+v, %v; want none for a retired id", pushes, err)
	}
	if got := f.state(t, "old", msg.Message.Envelope.ID); got != store.StateStored {
		t.Fatalf("state = %q, want the message waiting in the retired mailbox", got)
	}
}

func TestResumedSessionGetsTheMessagesThatWaitedForIt(t *testing.T) {
	f := setup(t, true)
	f.fake.Single = true
	start := func(id string) {
		t.Helper()
		agent := store.Agent{ID: id, Harness: "fake", PID: os.Getpid()}
		if err := f.svc.Hook(agent, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatal(err)
		}
	}
	start("old")
	start("new")
	msg, err := f.svc.Send(f.env(t, "asker", "old", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}

	start("old")

	a, err := f.st.Lookup("old")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Live() {
		t.Error("the resumed id is not live")
	}
	if got := f.state(t, "old", msg.Message.Envelope.ID); got != store.StateQueued {
		t.Errorf("state after resume = %q, want the waiting message queued", got)
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 1 {
		t.Fatalf("pushes = %d, %v; want the waiting message handed to the resumed session", len(pushes), err)
	}
}

func TestHookRefuseForeignAgent(t *testing.T) {
	t.Run("rejects live agent owned by another harness", func(t *testing.T) {
		f := setup(t, false)
		if err := f.st.Register(store.Agent{ID: "worker", Harness: "other", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		if err := f.st.SetState("worker", store.AgentBusy); err != nil {
			t.Fatal(err)
		}
		err := f.svc.Hook(store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored)
		var foreign ForeignAgent
		if !errors.As(err, &foreign) {
			t.Fatalf("Hook = %v, want ForeignAgent", err)
		}
		if foreign.ID != "worker" || foreign.Harness != "fake" || foreign.Owner != "other" {
			t.Errorf("ForeignAgent = %+v, want {ID:worker Harness:fake Owner:other}", foreign)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if got.Harness != "other" || got.State != store.AgentBusy {
			t.Errorf("existing entry = %+v, want untouched busy other agent", got)
		}
	})

	t.Run("allows unowned legacy entry", func(t *testing.T) {
		f := setup(t, false)
		if err := f.st.Register(store.Agent{ID: "worker", Harness: "", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.Hook(store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatalf("Hook over unowned entry = %v, want nil", err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if got.Harness != "fake" {
			t.Errorf("harness after takeover = %q, want fake", got.Harness)
		}
	})

	t.Run("allows hook that names no harness", func(t *testing.T) {
		f := setup(t, false)
		if err := f.st.Register(store.Agent{ID: "worker", Harness: "other", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.Hook(store.Agent{ID: "worker", Harness: "", PID: os.Getpid()}, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored); err != nil {
			t.Fatalf("Hook with empty agent harness = %v, want nil", err)
		}
	})
}

// A hook or send that changes the state holds the delivery lock, so a
// compaction that rewrites the entry has to read the state under it.
func TestHookCompactionKeepsAStateChangedAtTheSameMoment(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	release, err := f.st.LockDelivery("worker")
	if err != nil {
		t.Fatal(err)
	}
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid(), State: store.AgentBusy}
	plan := harness.HookPlan{Event: "session-start", KeepSession: true}
	compacted := make(chan error, 1)
	go func() { compacted <- f.svc.Hook(agent, plan, io.Discard, false, writeStored) }()
	select {
	case err := <-compacted:
		release()
		t.Fatalf("compaction did not wait for the delivery lock (err %v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	err = f.st.SetState("worker", store.AgentIdle)
	release()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-compacted; err != nil {
		t.Fatal(err)
	}
	got, err := f.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.AgentIdle {
		t.Errorf("state = %s, want the idle recorded while the compaction waited", got.State)
	}
}

// A turn hook looks the agent's session up in Configure, which takes a while: a
// record made in the meantime is newer than what that hook knows.
func TestHookTurnKeepsARecordMadeWhileItRegisters(t *testing.T) {
	turnStart := func(f *fixture, meanwhile func() error) error {
		plan := harness.HookPlan{Event: "turn-start", Configure: func(*store.Agent) error { return meanwhile() }}
		return f.svc.Hook(store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}, plan, io.Discard, false, writeStored)
	}

	t.Run("by its session start", func(t *testing.T) {
		f := setup(t, false)
		err := turnStart(f, func() error {
			agent := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/worker.sock", PID: os.Getpid()}
			return f.svc.Hook(agent, harness.HookPlan{Event: "session-start"}, io.Discard, false, writeStored)
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if got.Endpoint != "/tmp/worker.sock" || got.State != store.AgentBusy {
			t.Errorf("entry = %+v, want the session start's endpoint, and busy", got)
		}
	})

	t.Run("by another harness", func(t *testing.T) {
		f := setup(t, false)
		err := turnStart(f, func() error {
			return f.st.Register(store.Agent{ID: "worker", Harness: "other", PID: os.Getpid()})
		})
		var foreign ForeignAgent
		if !errors.As(err, &foreign) {
			t.Errorf("Hook = %v, want ForeignAgent", err)
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		if got.Harness != "other" || got.State != "" {
			t.Errorf("entry = %+v, want the other harness's, untouched", got)
		}
	})
}

// sessionStart runs id's session-start hook and returns what it wrote.
func (f *fixture) sessionStart(t *testing.T, id string, pid int, plan harness.HookPlan) string {
	t.Helper()
	plan.Event = "session-start"
	var out bytes.Buffer
	if err := f.svc.Hook(store.Agent{ID: id, Harness: "fake", PID: pid}, plan, &out, false, writeStored); err != nil {
		t.Fatalf("session-start of %s: %v", id, err)
	}
	return out.String()
}

func (f *fixture) archived(t *testing.T, id string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(f.st.Root(), "agents", "gone", id+".json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestHookSessionStartHandsOverMailWhenArchivingFails(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", deadPID, store.AgentBusy)
	if _, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil); err != nil {
		t.Fatal(err)
	}
	f.register(t, "stuck", deadPID, "")
	// A file where the mailbox goes keeps the delivery lock from being taken.
	if err := os.WriteFile(filepath.Join(f.st.Root(), "mail", "stuck"), nil, store.FileMode); err != nil {
		t.Fatal(err)
	}

	if out := f.sessionStart(t, "worker", deadPID, harness.HookPlan{}); out != "waiting\n" {
		t.Fatalf("session-start output = %q, want the waiting message", out)
	}
}

func TestHookSessionStartKeepsItsOwnEntryActive(t *testing.T) {
	f := setup(t, false)
	f.sessionStart(t, "new", deadPID, harness.HookPlan{})
	if f.archived(t, "new") {
		t.Error("the session that started was archived by its own start")
	}
}

func TestHookSessionStartOfAContinuedSessionArchives(t *testing.T) {
	f := setup(t, false)
	f.register(t, "old", deadPID, "")
	f.sessionStart(t, "new", os.Getpid(), harness.HookPlan{KeepSession: true})
	if !f.archived(t, "old") {
		t.Error("the gone agent was not archived")
	}
}

func TestHookSessionStartArchivesTheIDsItRetires(t *testing.T) {
	f := setup(t, false)
	f.fake.Single = true
	f.sessionStart(t, "old", os.Getpid(), harness.HookPlan{})
	f.sessionStart(t, "new", os.Getpid(), harness.HookPlan{})
	if !f.archived(t, "old") {
		t.Error("the id retired by this start was not archived by it")
	}
}

func TestHookSessionStartKeepsOrReplacesTheRecordedModel(t *testing.T) {
	const creator = "recado://local/manager"
	for _, tc := range []struct {
		name          string
		oldPID        int
		newPID        int
		newModel      string
		newLaunchedBy string
		keep          bool
		want          string
		wantLaunched  string
	}{
		{"a reported model wins on the same process", os.Getpid(), os.Getpid(), "gpt-6-luna", "", true, "gpt-6-luna", creator},
		{"a reported model wins on another process", deadPID, os.Getpid(), "gpt-6-luna", "", false, "gpt-6-luna", creator},
		{"same process /clear without a model keeps it", os.Getpid(), os.Getpid(), "", "", false, "claude-sonnet-4-5", creator},
		{"compaction in the same process without a model keeps it", os.Getpid(), os.Getpid(), "", "", true, "claude-sonnet-4-5", creator},
		{"another process without a model leaves it empty", deadPID, os.Getpid(), "", "", false, "", creator},
		{"the creator stays on the same process", os.Getpid(), os.Getpid(), "gpt-6-luna", "", false, "gpt-6-luna", creator},
		{"the creator stays across another process", deadPID, os.Getpid(), "", "", false, "", creator},
		{"a reported creator replaces it", deadPID, os.Getpid(), "", "recado://local/other", false, "", "recado://local/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, false)
			err := f.st.Register(store.Agent{
				ID: "worker", Harness: "fake", PID: tc.oldPID,
				LaunchedBy: creator, Model: "claude-sonnet-4-5",
			})
			if err != nil {
				t.Fatal(err)
			}
			plan := harness.HookPlan{Event: "session-start", KeepSession: tc.keep, Configure: func(a *store.Agent) error {
				a.Model = tc.newModel
				a.LaunchedBy = tc.newLaunchedBy
				return nil
			}}
			if err := f.svc.Hook(store.Agent{ID: "worker", Harness: "fake", PID: tc.newPID}, plan, io.Discard, false, writeStored); err != nil {
				t.Fatal(err)
			}
			got, err := f.st.Lookup("worker")
			if err != nil {
				t.Fatal(err)
			}
			if got.Model != tc.want {
				t.Errorf("model = %q, want %q", got.Model, tc.want)
			}
			if got.LaunchedBy != tc.wantLaunched {
				t.Errorf("launched_by = %q, want %q", got.LaunchedBy, tc.wantLaunched)
			}
		})
	}
}

func TestHookPromptStateChangesOnlyBetweenBusyAndAsking(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "waiting", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting := res.Message.Envelope.ID
	agent := store.Agent{ID: "worker", Harness: "fake", PID: os.Getpid()}
	hook := func(event string) store.Agent {
		t.Helper()
		var out bytes.Buffer
		if err := f.svc.Hook(agent, harness.HookPlan{Event: event, Silent: true}, &out, false, writeStored); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Errorf("%s hook wrote %q, want nothing", event, out.String())
		}
		got, err := f.st.Lookup("worker")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	asking := hook("asking")
	if asking.State != store.AgentAsking {
		t.Fatalf("state after asking = %q, want asking", asking.State)
	}
	if got := f.state(t, "worker", waiting); got != store.StateStored {
		t.Errorf("message state after asking = %q, want stored", got)
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 0 {
		t.Errorf("asking delivered %d messages, want none", len(pushes))
	}
	if got := hook("asking"); got.State != store.AgentAsking || got.StateTS != asking.StateTS {
		t.Errorf("second asking = %s at %s, want asking at %s", got.State, got.StateTS, asking.StateTS)
	}
	if got := hook("resumed"); got.State != store.AgentBusy {
		t.Errorf("state after resumed = %q, want busy", got.State)
	}
	if got := hook("resumed"); got.State != store.AgentBusy {
		t.Errorf("resumed on busy = %q, want busy", got.State)
	}
	if got := f.state(t, "worker", waiting); got != store.StateStored {
		t.Errorf("message state after resumed = %q, want stored", got)
	}

	// An asking event only moves a busy agent: idle stays idle so a push still
	// reaches it, and the mailbox is not touched.
	f.register(t, "idle", os.Getpid(), store.AgentIdle)
	before, err := f.st.Lookup("idle")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Hook(store.Agent{ID: "idle", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "asking", Silent: true}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	after, err := f.st.Lookup("idle")
	if err != nil {
		t.Fatal(err)
	}
	if after.State != store.AgentIdle || after.StateTS != before.StateTS {
		t.Errorf("asking idle = %s at %s, want idle at %s", after.State, after.StateTS, before.StateTS)
	}

	// An existing turn-start or turn-end also ends asking.
	f.register(t, "turns", os.Getpid(), store.AgentAsking)
	if err := f.svc.Hook(store.Agent{ID: "turns", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "turn-end", TurnEnd: harness.TurnEndIdle}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got, err := f.st.Lookup("turns"); err != nil || got.State != store.AgentIdle {
		t.Errorf("turn-end on asking = %v, %v; want idle", got.State, err)
	}
	if err := f.st.SetState("turns", store.AgentAsking); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Hook(store.Agent{ID: "turns", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored); err != nil {
		t.Fatal(err)
	}
	if got, err := f.st.Lookup("turns"); err != nil || got.State != store.AgentBusy {
		t.Errorf("turn-start on asking = %v, %v; want busy", got.State, err)
	}

	// Unknown agents are ignored, and a non-silent asking hook answers for
	// harness shims with an empty drained result.
	if err := f.svc.Hook(store.Agent{ID: "ghost", Harness: "fake", PID: os.Getpid()}, harness.HookPlan{Event: "asking", Silent: true}, io.Discard, false, writeStored); err != nil {
		t.Errorf("asking unknown agent = %v, want nil", err)
	}
	if _, err := f.st.Lookup("ghost"); !errors.Is(err, store.ErrUnknownAgent) {
		t.Errorf("asking unknown registered an agent: %v", err)
	}
	called := false
	standard := func(io.Writer, []store.Message, []store.Message, bool) error {
		called = true
		return nil
	}
	if err := f.svc.Hook(agent, harness.HookPlan{Event: "asking"}, io.Discard, true, standard); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Error("non-silent asking did not pass its empty drain to the harness adapter")
	}
}

func TestHookPromptStateNamedThreadOnlyChangesItsLiveEntry(t *testing.T) {
	const (
		threadA = "01a2231d-2d78-7922-9df2-27c155547f35"
		threadB = "01a2231d-b7a5-75c2-bc9e-e34da12e2b17"
	)
	f := setup(t, false)
	register := func(t *testing.T, id, endpoint string, pid int, state store.AgentState) {
		t.Helper()
		if err := f.st.Register(store.Agent{ID: id, Harness: "fake", Endpoint: endpoint, PID: pid, Started: time.Now().UTC(), State: state}); err != nil {
			t.Fatal(err)
		}
	}
	hook := func(t *testing.T, id, event, thread string) {
		t.Helper()
		plan := harness.HookPlan{Event: event, ThreadID: thread, Silent: true}
		if err := f.svc.Hook(store.Agent{ID: id, Harness: "fake"}, plan, io.Discard, false, writeStored); err != nil {
			t.Fatalf("%s %s of %s: %v", event, thread, id, err)
		}
	}
	state := func(t *testing.T, id string) store.Agent {
		t.Helper()
		got, err := f.st.Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	register(t, "live", threadA, os.Getpid(), store.AgentBusy)
	hook(t, "live", "asking", threadA)
	if got := state(t, "live"); got.State != store.AgentAsking {
		t.Errorf("live matching thread asking = %q, want asking", got.State)
	}
	hook(t, "live", "resumed", threadA)
	if got := state(t, "live"); got.State != store.AgentBusy {
		t.Errorf("live matching thread resumed = %q, want busy", got.State)
	}

	register(t, "old-thread", threadB, os.Getpid(), store.AgentBusy)
	hook(t, "old-thread", "asking", threadA)
	if got := state(t, "old-thread"); got.State != store.AgentBusy {
		t.Errorf("asking of the old thread = %q, want busy unchanged after /new", got.State)
	}
	if err := f.st.SetState("old-thread", store.AgentAsking); err != nil {
		t.Fatal(err)
	}
	hook(t, "old-thread", "resumed", threadA)
	if got := state(t, "old-thread"); got.State != store.AgentAsking {
		t.Errorf("resumed of the old thread = %q, want asking unchanged after /new", got.State)
	}

	register(t, "retired", threadA, deadPID, store.AgentBusy)
	if err := f.st.Rewrite(func() store.Agent {
		got := state(t, "retired")
		got.Retired = true
		return got
	}()); err != nil {
		t.Fatal(err)
	}
	hook(t, "retired", "asking", threadA)
	if got := state(t, "retired"); got.State != store.AgentBusy || !got.Retired {
		t.Errorf("asking of a retired session = %q retired %v, want busy retired unchanged", got.State, got.Retired)
	}

	register(t, "archived", threadA, deadPID, store.AgentBusy)
	if err := f.st.ArchiveGone(""); err != nil {
		t.Fatal(err)
	}
	if !f.archived(t, "archived") {
		t.Fatal("archived fixture is not archived")
	}
	hook(t, "archived", "asking", threadA)
	if got := state(t, "archived"); got.State != store.AgentBusy {
		t.Errorf("asking of an archived session = %q, want busy unchanged", got.State)
	}
	if !f.archived(t, "archived") {
		t.Error("asking of an archived session brought its entry back to the active directory")
	}

	register(t, "dead", threadA, deadPID, store.AgentAsking)
	hook(t, "dead", "resumed", threadA)
	if got := state(t, "dead"); got.State != store.AgentAsking {
		t.Errorf("resumed of a dead session = %q, want asking unchanged", got.State)
	}
}
