package store_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// deadPID is above Linux's and macOS's pid ceilings, so it is never live.
const deadPID = 1 << 22

type delivery struct {
	st   *store.Store
	svc  *deliver.Service
	fake *harness.Fake
}

// newDelivery registers "worker" on a harness that cannot queue while busy.
func newDelivery(t *testing.T, pid int) *delivery {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &harness.Fake{Dir: t.TempDir()}
	agent := store.Agent{ID: "worker", Harness: "fake", Endpoint: "/tmp/worker.sock", PID: pid, Started: time.Now().UTC()}
	if err := st.Register(agent); err != nil {
		t.Fatal(err)
	}
	return &delivery{st: st, fake: fake, svc: &deliver.Service{Store: st, Harnesses: harness.Set{fake}}}
}

func (d *delivery) setState(t *testing.T, state store.AgentState) {
	t.Helper()
	if err := d.st.SetState("worker", state); err != nil {
		t.Fatal(err)
	}
}

func (d *delivery) send(t *testing.T, env envelope.Envelope) deliver.Result {
	t.Helper()
	res, err := d.svc.Send(env, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (d *delivery) states(t *testing.T) []store.MessageState {
	t.Helper()
	msgs, err := d.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	var states []store.MessageState
	for _, msg := range msgs {
		states = append(states, msg.State)
	}
	return states
}

func (d *delivery) pushes(t *testing.T) int {
	t.Helper()
	pushes, err := d.fake.Pushes()
	if err != nil {
		t.Fatal(err)
	}
	return len(pushes)
}

func newEnvelope(t *testing.T, body string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local("asker"), addr.Local("worker"), envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSendParsesTheMailboxOnce(t *testing.T) {
	once := map[string]int{"inbox.jsonl": 1, "receipts.jsonl": 1}
	cases := []struct {
		name string
		pid  int
		then store.AgentState // the recipient's state when the counted send arrives
		fail bool
		want map[string]int
	}{
		{name: "gone", pid: deadPID, then: store.AgentIdle, want: once},
		{name: "busy", pid: os.Getpid(), then: store.AgentBusy, want: once},
		{name: "pushed", pid: os.Getpid(), then: store.AgentIdle, want: once},
		// One more read returns every unpushed message to stored.
		{name: "push failed", pid: os.Getpid(), then: store.AgentIdle, fail: true,
			want: map[string]int{"inbox.jsonl": 2, "receipts.jsonl": 2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDelivery(t, c.pid)
			d.setState(t, store.AgentBusy)
			for range 3 {
				d.send(t, newEnvelope(t, "waiting"))
			}
			d.setState(t, c.then)
			d.fake.Fail = c.fail
			got := map[string]int{}
			store.OnParse(d.st, func(name string) { got[name]++ })

			d.send(t, newEnvelope(t, "counted"))

			if !maps.Equal(got, c.want) {
				t.Errorf("parses = %v, want %v", got, c.want)
			}
		})
	}
}

func TestFailedPushReportsStored(t *testing.T) {
	d := newDelivery(t, os.Getpid())
	d.setState(t, store.AgentIdle)
	d.fake.Fail = true

	res := d.send(t, newEnvelope(t, "rejected"))

	if res.Pushed || res.Message.State != store.StateStored {
		t.Errorf("result = pushed %v, state %q; want not pushed, stored", res.Pushed, res.Message.State)
	}
}

// readThenReject is a push that fails after the recipient already marked the
// message read, as a Stop hook can while a push is in flight.
type readThenReject struct {
	*harness.Fake
	st *store.Store
}

func (h readThenReject) Push(agent store.Agent, msg harness.Outgoing) error {
	if err := h.st.MarkRead(agent.ID, []string{msg.Envelope.ID}); err != nil {
		return err
	}
	return errors.New("rejected")
}

func TestFailedPushLeavesAReadMessageRead(t *testing.T) {
	d := newDelivery(t, os.Getpid())
	d.setState(t, store.AgentIdle)
	d.svc.Harnesses = harness.Set{readThenReject{d.fake, d.st}}

	res := d.send(t, newEnvelope(t, "seen during the push"))

	if res.Pushed || res.Message.State != store.StateRead {
		t.Errorf("result = pushed %v, state %q; want not pushed, read", res.Pushed, res.Message.State)
	}
	if got := d.states(t); len(got) != 1 || got[0] != store.StateRead {
		t.Errorf("states = %v, want read", got)
	}
}

func TestSendSucceedsWhenTheClaimCannotBeRecorded(t *testing.T) {
	d := newDelivery(t, os.Getpid())
	d.setState(t, store.AgentIdle)
	store.FailReceiptWrites(d.st)

	res := d.send(t, newEnvelope(t, "hi"))

	if res.Pushed || res.Message.State != store.StateStored || res.Message.Short == "" {
		t.Errorf("result = %+v, want stored with a short id and not pushed", res)
	}
	if got := d.states(t); len(got) != 1 || got[0] != store.StateStored {
		t.Errorf("states = %v, want stored", got)
	}
	if n := d.pushes(t); n != 0 {
		t.Errorf("pushes = %d, want 0", n)
	}
}

func TestSendingAStoredIDAgainAddsNothing(t *testing.T) {
	d := newDelivery(t, os.Getpid())
	env := newEnvelope(t, "once")
	send := func(state store.AgentState, pushed bool, want store.MessageState, pushes int) {
		t.Helper()
		d.setState(t, state)
		res := d.send(t, env)
		if res.Pushed != pushed || res.Message.State != want || res.Message.Short == "" {
			t.Errorf("%s: result = pushed %v, state %q, short %q; want %v, %q", state, res.Pushed, res.Message.State, res.Message.Short, pushed, want)
		}
		if got := d.states(t); len(got) != 1 {
			t.Errorf("%s: mailbox holds %d messages, want 1", state, len(got))
		}
		if n := d.pushes(t); n != pushes {
			t.Errorf("%s: pushes = %d, want %d", state, n, pushes)
		}
	}

	send(store.AgentBusy, false, store.StateStored, 0)
	send(store.AgentBusy, false, store.StateStored, 0)
	send(store.AgentIdle, true, store.StateQueued, 1)
	send(store.AgentIdle, false, store.StateQueued, 1)
	if err := d.st.MarkRead("worker", []string{env.ID}); err != nil {
		t.Fatal(err)
	}
	send(store.AgentIdle, false, store.StateRead, 1)
	// A send to a busy or gone recipient reports the message's current state, whatever it is.
	send(store.AgentBusy, false, store.StateRead, 1)
}

func TestSendToForeignNamespaceEntryStores(t *testing.T) {
	d := newDelivery(t, os.Getpid())
	a, err := d.st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	a.PIDNamespace = "pid:[foreign-namespace]"
	if err := d.st.Rewrite(a); err != nil {
		t.Fatal(err)
	}

	res := d.send(t, newEnvelope(t, "waiting for a container"))
	if !res.Gone || res.Pushed || res.Message.State != store.StateStored {
		t.Errorf("result = gone %v, pushed %v, state %q; want gone, not pushed, stored", res.Gone, res.Pushed, res.Message.State)
	}
	if got := d.states(t); len(got) != 1 || got[0] != store.StateStored {
		t.Errorf("mailbox states = %v, want one stored message", got)
	}
	if n := d.pushes(t); n != 0 {
		t.Errorf("pushes = %d, want none", n)
	}
}
