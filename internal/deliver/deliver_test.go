package deliver

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

type fixture struct {
	svc  *Service
	st   *store.Store
	fake *harness.Fake
}

func setup(t *testing.T, queue bool) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &harness.Fake{Dir: t.TempDir(), Queue: queue}
	return &fixture{
		svc:  &Service{Store: st, Harnesses: harness.Set{fake}},
		st:   st,
		fake: fake,
	}
}

func (f *fixture) register(t *testing.T, id string, pid int, state store.AgentState) {
	t.Helper()
	err := f.st.Register(store.Agent{
		ID:       id,
		Harness:  "fake",
		Endpoint: "/tmp/" + id + ".sock",
		PID:      pid,
		Started:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if state != "" {
		if err := f.st.SetState(id, state); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) env(t *testing.T, from, to, kind, body string, meta map[string]string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local(from), addr.Local(to), kind, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (f *fixture) state(t *testing.T, mailbox, msgID string) store.MessageState {
	t.Helper()
	msg, err := f.st.Resolve(mailbox, msgID)
	if err != nil {
		t.Fatal(err)
	}
	return msg.State
}

func TestPushDecision(t *testing.T) {
	cases := []struct {
		name       string
		queues     bool
		pid        int
		state      store.AgentState
		wantPushed bool
		wantState  store.MessageState
	}{
		{"live harness that queues, busy", true, os.Getpid(), store.AgentBusy, true, store.StateQueued},
		{"live harness that queues, asking", true, os.Getpid(), store.AgentAsking, true, store.StateQueued},
		{"live harness that queues, no state", true, os.Getpid(), "", true, store.StateQueued},
		{"live harness that cannot queue, idle", false, os.Getpid(), store.AgentIdle, true, store.StateQueued},
		{"live harness that cannot queue, busy", false, os.Getpid(), store.AgentBusy, false, store.StateStored},
		{"live harness that cannot queue, asking", false, os.Getpid(), store.AgentAsking, false, store.StateStored},
		{"live harness that cannot queue, no state", false, os.Getpid(), "", false, store.StateStored},
		{"dead harness that queues", true, deadPID, store.AgentIdle, false, store.StateStored},
		{"dead harness that cannot queue", false, deadPID, store.AgentIdle, false, store.StateStored},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t, c.queues)
			f.register(t, "worker", c.pid, c.state)

			res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil), nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.Pushed != c.wantPushed {
				t.Errorf("Pushed = %v, want %v", res.Pushed, c.wantPushed)
			}
			if got := f.state(t, "worker", res.Message.Envelope.ID); got != c.wantState {
				t.Errorf("state = %q, want %q", got, c.wantState)
			}
			pushes, err := f.fake.Pushes()
			if err != nil {
				t.Fatal(err)
			}
			if pushed := len(pushes) == 1; pushed != c.wantPushed {
				t.Errorf("harness saw %d pushes, want pushed=%v", len(pushes), c.wantPushed)
			}
			if res.Message.Short == "" {
				t.Error("no short id returned")
			}
		})
	}
}

func TestDeliverReturnsMailboxShortIDWithBacklogCollision(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	older := f.env(t, "asker", "worker", envelope.KindMessage, "older", nil)
	older.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y4V6T7"
	if _, err := f.st.Append("worker", older, false); err != nil {
		t.Fatal(err)
	}
	newer := f.env(t, "asker", "worker", envelope.KindMessage, "newer", nil)
	newer.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"

	res, err := f.svc.Send(newer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed || res.Message.State != store.StateQueued || res.Message.Short != "5v6t7" {
		t.Fatalf("Deliver = %+v, want the newer message queued with short id 5v6t7", res)
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 2 || pushes[0].Body != "older" || pushes[1].Body != "newer" {
		t.Fatalf("pushes = %+v, want older then newer", pushes)
	}
}

func TestPushIsNotDeliveredAgainByDrain(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)

	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed {
		t.Fatal("message was not pushed to a live, queueing harness")
	}

	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 0 || len(drained.Stored) != 0 {
		t.Errorf("Drain = %d pushed, %d stored; want nothing: the push already delivered it", len(drained.Pushed), len(drained.Stored))
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 1 {
		t.Errorf("harness saw %d pushes, want 1", len(pushes))
	}
}

func TestDrainDeliversStoredMessagesInOrder(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)

	for _, body := range []string{"first", "second"} {
		if _, err := f.st.Append("worker", f.env(t, "asker", "worker", envelope.KindMessage, body, nil), false); err != nil {
			t.Fatal(err)
		}
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes before drain = %d, %v; want none", len(pushes), err)
	}

	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 2 || len(drained.Stored) != 0 {
		t.Fatalf("Drain = %d pushed, %d stored; want 2 and 0", len(drained.Pushed), len(drained.Stored))
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 2 || pushes[0].Body != "first" || pushes[1].Body != "second" {
		t.Fatalf("pushed = %+v, want first then second", pushes)
	}

	again, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Pushed)+len(again.Stored) != 0 {
		t.Errorf("second Drain delivered %d messages again", len(again.Pushed)+len(again.Stored))
	}
}

func TestRejectedPushStaysStored(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	f.fake.Fail = true

	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil), nil)
	if err != nil {
		t.Fatalf("Deliver: %v; a rejected push is not a send failure", err)
	}
	if res.Pushed {
		t.Error("Pushed = true, want false")
	}
	if got := f.state(t, "worker", res.Message.Envelope.ID); got != store.StateStored {
		t.Errorf("state = %q, want %q", got, store.StateStored)
	}

	f.fake.Fail = false
	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 1 {
		t.Errorf("Drain pushed %d, want 1: the stored message is retried", len(drained.Pushed))
	}
}

func TestDrainReleasesWhatTheHarnessRefuses(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	f.fake.Fail = true

	var ids []string
	for _, body := range []string{"first", "second"} {
		env := f.env(t, "asker", "worker", envelope.KindMessage, body, nil)
		ids = append(ids, env.ID)
		if _, err := f.svc.Send(env, nil); err != nil {
			t.Fatal(err)
		}
	}
	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Stored)+len(drained.Pushed) != 0 {
		t.Fatalf("Drain = %+v, want refused messages left for retry", drained)
	}
	for _, id := range ids {
		if got := f.state(t, "worker", id); got != store.StateStored {
			t.Errorf("state = %q, want stored", got)
		}
	}
	f.fake.Fail = false
	again, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Pushed) != 2 {
		t.Errorf("retry pushed %d messages, want both", len(again.Pushed))
	}
}

func TestDrainOfGoneAgentReturnsStoredWithoutPush(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", deadPID, "")
	if _, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil), nil); err != nil {
		t.Fatal(err)
	}
	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Stored) != 1 || len(drained.Pushed) != 0 {
		t.Errorf("Drain = %d stored, %d pushed; want 1 stored for the caller", len(drained.Stored), len(drained.Pushed))
	}
}

func TestConcurrentDrainsClaimEachMessageOnce(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	for range 10 {
		env := f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil)
		if _, err := f.st.Append("worker", env, false); err != nil {
			t.Fatal(err)
		}
	}

	const drains = 10
	var wg sync.WaitGroup
	seen := make(chan string, 2*drains)
	for range drains {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drained, err := f.svc.drain("worker")
			if err != nil {
				t.Errorf("Drain: %v", err)
				return
			}
			for _, m := range append(drained.Pushed, drained.Stored...) {
				seen <- m.Envelope.ID
			}
		}()
	}
	wg.Wait()
	close(seen)

	unique := map[string]bool{}
	for id := range seen {
		if unique[id] {
			t.Errorf("message %s was handed out by two drains", id)
		}
		unique[id] = true
	}
	if len(unique) != 10 {
		t.Errorf("%d messages handed out, want 10", len(unique))
	}
}

func TestUnknownRecipient(t *testing.T) {
	f := setup(t, true)
	_, err := f.svc.Send(f.env(t, "asker", "nobody", envelope.KindMessage, "hi", nil), nil)
	if !errors.Is(err, store.ErrUnknownAgent) {
		t.Errorf("Deliver(unknown) error = %v, want store.ErrUnknownAgent", err)
	}
}

func TestRemoteRecipientIsRejected(t *testing.T) {
	f := setup(t, true)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	remote, err := addr.Parse("recado://rpi/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), remote, "", "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Send(env, nil); err == nil {
		t.Error("Deliver(remote) without a machine registry succeeded")
	}
}

func TestRepliesReachTheRightAsker(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	f.register(t, "asker-a", os.Getpid(), store.AgentIdle)
	f.register(t, "asker-b", os.Getpid(), store.AgentIdle)

	questions := map[string]envelope.Envelope{}
	for _, asker := range []string{"asker-a", "asker-b"} {
		env := f.env(t, asker, "worker", envelope.KindQuestion, asker+" asks", map[string]string{
			"item": asker, "report": ".agents/reports/" + asker + ".md",
		})
		if _, err := f.svc.Send(env, nil); err != nil {
			t.Fatal(err)
		}
		questions[asker] = env
	}

	for _, asker := range []string{"asker-a", "asker-b"} {
		msg, err := f.st.Resolve("worker", questions[asker].ID)
		if err != nil {
			t.Fatal(err)
		}
		res, err := f.svc.Reply(addr.Local("worker"), msg.Short, "answer for "+asker, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Message.Envelope.To != addr.Local(asker) {
			t.Errorf("reply to %s went to %s", asker, res.Message.Envelope.To)
		}
	}

	for _, asker := range []string{"asker-a", "asker-b"} {
		msgs, err := f.st.Messages(asker)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 {
			t.Fatalf("%s has %d messages, want 1 answer", asker, len(msgs))
		}
		answer := msgs[0].Envelope
		if answer.Kind != envelope.KindAnswer {
			t.Errorf("%s got kind %q, want answer", asker, answer.Kind)
		}
		if answer.Body != "answer for "+asker {
			t.Errorf("%s got %q, want its own answer", asker, answer.Body)
		}
		if answer.From != addr.Local("worker") {
			t.Errorf("%s got from %q, want the worker", asker, answer.From)
		}
		question := questions[asker]
		if answer.ReplyTo != question.ID {
			t.Errorf("%s answer reply_to = %q, want %q", asker, answer.ReplyTo, question.ID)
		}
		for k, v := range question.Meta {
			if answer.Meta[k] != v {
				t.Errorf("%s answer meta[%s] = %q, want %q copied from the question", asker, k, answer.Meta[k], v)
			}
		}
	}
}

func TestReplyToUnknownID(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	if _, err := f.svc.Reply(addr.Local("worker"), "abcd", "x", nil); !errors.Is(err, store.ErrUnknownID) {
		t.Errorf("Reply(unknown id) error = %v, want store.ErrUnknownID", err)
	}
}

func TestDeliverPushesOlderStoredMessagesFirst(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	older := f.env(t, "asker", "worker", envelope.KindMessage, "older", nil)
	if _, err := f.st.Append("worker", older, false); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetState("worker", store.AgentIdle); err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "newer", nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pushed {
		t.Fatal("the new message was not pushed to the idle agent")
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 2 || pushes[0].Body != "older" || pushes[1].Body != "newer" {
		t.Fatalf("pushed = %+v, want the stored backlog first, oldest first", pushes)
	}
	for _, m := range []envelope.Envelope{older, res.Message.Envelope} {
		if got := f.state(t, "worker", m.ID); got != store.StateQueued {
			t.Errorf("%s state = %q, want %q", m.ID, got, store.StateQueued)
		}
	}
}

type gatedHarness struct {
	harness.Fake
	started   chan struct{}
	release   chan struct{}
	failFirst bool

	mu    sync.Mutex
	calls int
}

func (g *gatedHarness) Push(agent store.Agent, msg harness.Outgoing) error {
	g.mu.Lock()
	g.calls++
	call := g.calls
	g.mu.Unlock()
	select {
	case g.started <- struct{}{}:
	default:
	}
	<-g.release
	if g.failFirst && call == 1 {
		return errors.New("push rejected")
	}
	return g.Fake.Push(agent, msg)
}

func TestTurnEndWaitsForInFlightFailedPush(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := &gatedHarness{
		Fake:      harness.Fake{Dir: t.TempDir()},
		started:   make(chan struct{}, 1),
		release:   make(chan struct{}),
		failFirst: true,
	}
	f := &fixture{svc: &Service{Store: st, Harnesses: harness.Set{h}}, st: st}
	f.register(t, "worker", os.Getpid(), store.AgentIdle)

	delivered := make(chan error, 1)
	go func() {
		_, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "wake", nil), nil)
		delivered <- err
	}()
	<-h.started

	type result struct {
		drained drainResult
		err     error
	}
	turnEnd := make(chan result, 1)
	go func() {
		var d drainResult
		write := func(_ io.Writer, pushed, stored []store.Message, _ bool) error {
			d = drainResult{Pushed: pushed, Stored: stored}
			return nil
		}
		err := f.svc.Hook(store.Agent{ID: "worker"}, harness.HookPlan{Event: "turn-end"}, io.Discard, false, write)
		turnEnd <- result{d, err}
	}()

	select {
	case got := <-turnEnd:
		close(h.release)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		if len(got.drained.Pushed)+len(got.drained.Stored) != 1 {
			t.Fatalf("the turn-end drain delivered %d messages, want the one released by the failed push", len(got.drained.Pushed)+len(got.drained.Stored))
		}
	case <-time.After(200 * time.Millisecond):
		close(h.release)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		got := <-turnEnd
		if got.err != nil {
			t.Fatal(got.err)
		}
		if len(got.drained.Pushed) != 1 || len(got.drained.Stored) != 0 {
			t.Fatalf("turn-end drain = %d pushed, %d stored; want the failed push retried", len(got.drained.Pushed), len(got.drained.Stored))
		}
	}
}

type queueGate struct {
	harness.Fake
	entered chan struct{}
	resume  chan struct{}
}

func (g *queueGate) QueuesWhileBusy() bool {
	close(g.entered)
	<-g.resume
	return g.Fake.Queue
}

func TestTurnStartWaitsForInFlightDelivery(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := &queueGate{
		Fake:    harness.Fake{Dir: t.TempDir()},
		entered: make(chan struct{}),
		resume:  make(chan struct{}),
	}
	f := &fixture{svc: &Service{Store: st, Harnesses: harness.Set{h}}, st: st}
	f.register(t, "worker", os.Getpid(), store.AgentIdle)

	delivered := make(chan error, 1)
	go func() {
		_, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "mid-turn", nil), nil)
		delivered <- err
	}()
	<-h.entered

	turnDone := make(chan error, 1)
	go func() {
		turnDone <- f.svc.Hook(store.Agent{ID: "worker"}, harness.HookPlan{Event: "turn-start"}, io.Discard, false, writeStored)
	}()

	select {
	case err := <-turnDone:
		if err != nil {
			t.Fatal(err)
		}
		close(h.resume)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		if pushes, err := h.Pushes(); err != nil || len(pushes) != 0 {
			t.Fatalf("pushes = %d, %v; a non-queueing harness was pushed to after turn-start recorded busy", len(pushes), err)
		}
	case <-time.After(200 * time.Millisecond):
		close(h.resume)
		if err := <-delivered; err != nil {
			t.Fatal(err)
		}
		if err := <-turnDone; err != nil {
			t.Fatal(err)
		}
		if pushes, err := h.Pushes(); err != nil || len(pushes) != 1 {
			t.Fatalf("pushes = %d, %v; want the delivery completed before the turn was recorded", len(pushes), err)
		}
	}
}

func TestDeliverRendersTheMessageForTheRecipient(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	f.svc.Now = func() time.Time { return sent.Add(time.Hour) }
	env := f.env(t, "asker", "worker", envelope.KindQuestion, "which branch?", map[string]string{"item": "login"})
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.TS = sent
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	want := "[recado] from asker · question · item=login (id v6t7)\n" +
		"which branch?\n" +
		"reply with: recado reply v6t7 \"…\""
	if len(texts) != 1 || texts[0] != want {
		t.Fatalf("harness got %q, want the message rendered with the recipient's short id:\n%s", texts, want)
	}
}

func TestDeliverNotesALateMessagePushedToTheHarness(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	sent := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	f.svc.Now = func() time.Time { return sent.Add(3 * 24 * time.Hour) }
	env := f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil)
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	env.TS = sent
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	texts, err := f.fake.Texts()
	if err != nil {
		t.Fatal(err)
	}
	want := "[recado] from asker · message · sent 3 days ago (id v6t7)\nhi"
	if len(texts) != 1 || texts[0] != want {
		t.Fatalf("harness got %q, want %q", texts, want)
	}
}

func TestDrainReportsEachMessageItHandedOver(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentIdle)
	var second string
	for _, body := range []string{"first", "second"} {
		env := f.env(t, "asker", "worker", envelope.KindMessage, body, nil)
		if body == "second" {
			second = env.ID
		}
		if _, err := f.st.Append("worker", env, false); err != nil {
			t.Fatal(err)
		}
	}
	f.fake.FailAfter = 2

	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 1 || len(drained.Stored) != 0 {
		t.Fatalf("Drain = %d pushed, %d stored; want only the first handed over", len(drained.Pushed), len(drained.Stored))
	}
	if got := f.state(t, "worker", second); got != store.StateStored {
		t.Errorf("second message state = %q, want stored", got)
	}
	pushes, err := f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 1 || pushes[0].Body != "first" {
		t.Fatalf("pushes = %+v, want only the first message", pushes)
	}

	f.fake.FailAfter = 0
	again, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Pushed) != 1 || again.Pushed[0].Envelope.ID != second {
		t.Fatalf("second Drain = %+v, want only the second message", again.Pushed)
	}
	pushes, err = f.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pushes) != 2 || pushes[0].Body != "first" || pushes[1].Body != "second" {
		t.Fatalf("pushes = %+v, want first then second with no duplicate", pushes)
	}
}

func TestDrainLeavesMessagesForABusyNonQueueingHarness(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentBusy)
	if _, err := f.svc.Send(f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil), nil); err != nil {
		t.Fatal(err)
	}

	drained, err := f.svc.drain("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 0 || len(drained.Stored) != 1 {
		t.Fatalf("Drain = %d pushed, %d stored; want the message left for the turn-end hook", len(drained.Pushed), len(drained.Stored))
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %d, %v; want none: the harness was busy", len(pushes), err)
	}
}

func TestDrainLockedLeavesMessagesForAnAskingNonQueueingHarness(t *testing.T) {
	f := setup(t, false)
	f.register(t, "worker", os.Getpid(), store.AgentAsking)
	env := f.env(t, "asker", "worker", envelope.KindMessage, "hi", nil)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}

	release, err := f.st.LockDelivery("worker")
	if err != nil {
		t.Fatal(err)
	}
	drained, err := f.svc.drainLocked("worker")
	release()
	if err != nil {
		t.Fatal(err)
	}
	if len(drained.Pushed) != 0 || len(drained.Stored) != 1 {
		t.Fatalf("drainLocked = %d pushed, %d stored; want the message left for the turn-end hook", len(drained.Pushed), len(drained.Stored))
	}
	if pushes, err := f.fake.Pushes(); err != nil || len(pushes) != 0 {
		t.Fatalf("pushes = %d, %v; want none: the harness was asking", len(pushes), err)
	}
}
