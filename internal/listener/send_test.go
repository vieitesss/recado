package listener

import (
	"context"
	"errors"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

// sendNode is one of the machines of a sending test.
type sendNode struct {
	name, id string
	address  string
	reg      *machine.Registry
	st       *store.Store
	key      *peer.Key
}

func newSendNode(t *testing.T, name, id string) *sendNode {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[self]\nid = \""+id+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := peer.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return &sendNode{
		name: name, id: id, address: loopbackListenAddr(t), st: st, key: key,
		reg: &machine.Registry{Path: path, Kinds: machine.DefaultKinds()},
	}
}

func (n *sendNode) pin(t *testing.T, other *sendNode) {
	t.Helper()
	if err := n.reg.SetPeer(machine.Peer{Name: other.name, ID: other.id, Address: other.address, Key: other.key.Fingerprint()}); err != nil {
		t.Fatal(err)
	}
}

// on opens the node's Peer port until the returned function closes it.
func (n *sendNode) on(t *testing.T) (off func()) {
	t.Helper()
	server := &peer.Server{
		Service:  &deliver.Service{Store: n.st, Machines: n.reg},
		Machines: n.reg,
		Key:      n.key,
		Log:      io.Discard,
	}
	ln, err := net.Listen("tcp", n.address)
	if err != nil {
		t.Fatal(err)
	}
	srv := server.HTTPServer()
	srv.ErrorLog = stdlog.New(io.Discard, "", 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.ServeTLS(ln, "", ""); err != http.ErrServerClosed {
			t.Errorf("serve: %v", err)
		}
	}()
	var closed bool
	off = func() {
		if !closed {
			closed = true
			_ = srv.Close()
			<-done
		}
	}
	t.Cleanup(off)
	return off
}

// register adds a live agent, so that the node accepts messages for it.
func (n *sendNode) register(t *testing.T, id string, pid int) {
	t.Helper()
	if err := n.st.Register(store.Agent{ID: id, Harness: "fake", Name: id, CWD: "/work/" + id, PID: pid, Started: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

// hold sends body to the worker on to, which is off, so that it is held.
func (n *sendNode) hold(t *testing.T, to *sendNode, body string) {
	t.Helper()
	target, err := addr.Parse("recado://" + to.name + "/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), target, envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := &deliver.Service{Store: n.st, Machines: n.reg, SendPeerContext: peer.SenderContext(n.reg)}
	res, err := svc.Send(env, nil)
	if err != nil || !res.Held {
		t.Fatalf("Send = %+v, %v; want it held", res, err)
	}
}

func (n *sendNode) listener() Listener {
	l := New(n.st, nil, n.reg)
	l.pollEvery = 5 * time.Millisecond
	l.retryFirst, l.retryMax = 10*time.Millisecond, 40*time.Millisecond
	l.Start = func() error { return nil }
	return l
}

func run(t *testing.T, l Listener) *listenerRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &listenerRun{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(r.done)
		r.err = l.Run(ctx)
	}()
	t.Cleanup(func() { r.stop(t) })
	return r
}

func bodies(t *testing.T, st *store.Store) []string {
	t.Helper()
	msgs, err := st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Envelope.Body)
	}
	return got
}

func heldCount(t *testing.T, st *store.Store, peerID string) int {
	t.Helper()
	msgs, err := st.HeldForPeer(peerID)
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

// pairOff returns two pinned machines, beta with a live worker and its port
// closed.
func pairOff(t *testing.T) (alpha, beta *sendNode) {
	t.Helper()
	alpha, beta = newSendNode(t, "alpha", "alpha1111"), newSendNode(t, "beta", "beta1111")
	alpha.pin(t, beta)
	beta.pin(t, alpha)
	beta.register(t, "worker", os.Getpid())
	return alpha, beta
}

func TestRunSendsHeldMessagesOnceThePeerIsOn(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "one")
	alpha.hold(t, beta, "two")
	l := alpha.listener()
	run(t, l)
	waitListener(t, "the unreachable peer in the log", func() bool { return logCount(l, `cannot reach machine "beta"`) > 0 })
	time.Sleep(100 * time.Millisecond) // several tries, logged once
	beta.on(t)
	waitListener(t, "the held messages to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
	if got := bodies(t, beta.st); len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Errorf("beta got %q, want one then two", got)
	}
	waitListener(t, "the peer reached again in the log", func() bool { return logCount(l, `reached machine "beta" again`) > 0 })
	if n := logCount(l, `cannot reach machine "beta"`); n != 1 {
		t.Errorf("unreachable logged %d times, want once", n)
	}
}

func logCount(l Listener, part string) int {
	data, _ := os.ReadFile(l.logPath())
	return strings.Count(string(data), part)
}

// child starts a process an agent can be registered for, and returns how to end
// it.
func child(t *testing.T) (pid int, end func()) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	end = func() { once.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) }
	t.Cleanup(end)
	return cmd.Process.Pid, end
}

func (n *sendNode) listen(t *testing.T) {
	t.Helper()
	n.address = loopbackListenAddr(t)
	data, err := os.ReadFile(n.reg.Path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "[self]\n", "[self]\nlisten = \""+n.address+"\"\n", 1))
	if err := os.WriteFile(n.reg.Path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *listenerRun) wait(t *testing.T) {
	t.Helper()
	waitListener(t, "the listener to end", r.exited)
}

func TestRunSendsAfterTheLastAgentEndedWithItsPortClosed(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.listen(t)
	pid, end := child(t)
	alpha.register(t, "asker", pid)
	alpha.hold(t, beta, "one")
	r := run(t, alpha.listener())
	waitListener(t, "the port to open", func() bool { return listening(alpha.address) })
	end()
	waitListener(t, "the port to close", func() bool { return !listening(alpha.address) })
	if r.exited() {
		t.Fatalf("the listener ended with a message held: %v", r.err)
	}
	beta.on(t)
	r.wait(t) // nothing is left to send
	if got := bodies(t, beta.st); len(got) != 1 || heldCount(t, alpha.st, beta.id) != 0 {
		t.Errorf("beta got %q, want the held message", got)
	}
}

func TestRunGivesUpAfterTheLimitUntilASessionStarts(t *testing.T) {
	alpha, beta := pairOff(t)
	pid, end := child(t)
	alpha.register(t, "asker", pid)
	alpha.hold(t, beta, "one")
	l := alpha.listener()
	l.heldFor = 500 * time.Millisecond
	r := run(t, l)
	waitListener(t, "a try", func() bool { return logCount(l, "cannot reach") > 0 })
	ended := time.Now()
	end()
	r.wait(t)
	if lived := time.Since(ended); lived < 300*time.Millisecond {
		t.Errorf("ended %v after the last agent, want about the limit", lived)
	}
	beta.on(t)
	// A replaced process counts from the agent's end too.
	run(t, l).wait(t)
	if heldCount(t, alpha.st, beta.id) != 1 {
		t.Fatal("a listener started after the limit sent the message")
	}
	alpha.register(t, "next", os.Getpid())
	var started *listenerRun
	l.Start = func() error { started = run(t, l); return nil }
	if err := l.Wake(); err != nil || started == nil {
		t.Fatalf("Wake = %v, started %v; want a listener started", err, started != nil)
	}
	waitListener(t, "the message to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
}

func TestWakeWithoutAnAgentStartsItForASend(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.hold(t, beta, "one")
	l := alpha.listener()
	l.heldFor = 200 * time.Millisecond
	// A clock the test moves: on a busy machine Wake's own writes can take
	// longer than the limit.
	now := time.Now()
	l.now = func() time.Time { return now }
	l.noteAgent()
	now = now.Add(300 * time.Millisecond) // past the limit
	started := false
	l.Start = func() error { started = true; return nil }
	if err := l.EnsureRunning(); err != nil || started {
		t.Fatalf("EnsureRunning = %v, started %v after the limit; want nothing", err, started)
	}
	if err := l.Wake(); err != nil || !started {
		t.Fatalf("Wake = %v, started %v; want a listener started", err, started)
	}
}

func TestRunSendsToAPeerThatIsOnWhileAnotherIsOff(t *testing.T) {
	alpha, beta := pairOff(t)
	gamma := newSendNode(t, "gamma", "gamma1111")
	alpha.pin(t, gamma)
	gamma.pin(t, alpha)
	gamma.register(t, "worker", os.Getpid())
	// gamma takes the connection and says nothing, so that a try to it lasts.
	silent, err := net.Listen("tcp", gamma.address)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	alpha.hold(t, gamma, "to gamma")
	alpha.hold(t, beta, "to beta")
	run(t, alpha.listener())
	waitSending(t, alpha, gamma.id)
	beta.on(t)
	waitListener(t, "beta's message to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
	if heldCount(t, alpha.st, gamma.id) != 1 {
		t.Error("gamma's message left its queue")
	}
}

func TestRunTriesANewMessageAtOnce(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "one")
	l := alpha.listener()
	l.retryFirst, l.retryMax = time.Hour, time.Hour
	run(t, l)
	waitListener(t, "a try", func() bool { return logCount(l, "cannot reach") > 0 })
	beta.on(t)
	// Saved without trying, so that only the listener can send it.
	if err := alpha.st.EnqueueHeld(beta.id, newHeld(t, "two"), time.Now()); err != nil {
		t.Fatal(err)
	}
	waitListener(t, "the messages to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
}

func TestRunDoesNotWaitOutADelayAfterASleep(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "one")
	l := alpha.listener()
	l.retryFirst, l.retryMax = time.Hour, time.Hour
	var slept atomic.Bool
	l.now = func() time.Time {
		if slept.Load() {
			return time.Now().Add(time.Minute)
		}
		return time.Now()
	}
	run(t, l)
	waitListener(t, "a try", func() bool { return logCount(l, "cannot reach") > 0 })
	beta.on(t)
	slept.Store(true)
	waitListener(t, "the message to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
}

func newHeld(t *testing.T, body string) envelope.Envelope {
	t.Helper()
	target, err := addr.Parse("recado://beta/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("asker"), target, envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestRunLeavesAPeerWithAWrongKeyUntilASessionStarts(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "one")
	// beta answers with another key than the pinned one.
	other := newSendNode(t, "other", "other1111")
	real := beta.key
	beta.key = other.key
	off := beta.on(t)
	l := alpha.listener()
	run(t, l)
	waitListener(t, "the key failure", func() bool { return logCount(l, "cannot reach") > 0 })
	off()
	beta.key = real
	beta.on(t)
	time.Sleep(200 * time.Millisecond) // many delays long
	if heldCount(t, alpha.st, beta.id) != 1 {
		t.Fatal("tried again after a wrong key with no send or session start")
	}
	if err := l.Wake(); err != nil {
		t.Fatal(err)
	}
	waitListener(t, "the message to arrive", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
}

func TestRunDoesNotSendToAMachinePinnedAgainUnderAnotherID(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "for the old machine")
	replacement := newSendNode(t, "beta", "beta2222")
	replacement.pin(t, alpha)
	replacement.register(t, "worker", os.Getpid())
	replacement.on(t)
	alpha.pin(t, replacement)
	run(t, alpha.listener()).wait(t)
	if heldCount(t, alpha.st, beta.id) != 1 || len(bodies(t, replacement.st)) != 0 {
		t.Errorf("held = %d, the new machine got %q; want it kept and not sent", heldCount(t, alpha.st, beta.id), bodies(t, replacement.st))
	}
}

// waitSending waits for a try to the Peer to hold the lock to send.
func waitSending(t *testing.T, from *sendNode, peerID string) {
	t.Helper()
	waitListener(t, "a try to hold the lock to send", func() bool {
		release, ok, err := from.st.TryLockHeldSender(peerID)
		if ok {
			release()
		}
		return err == nil && !ok
	})
}

func TestRunGivesUpATryToAPeerBeingRemoved(t *testing.T) {
	alpha, beta := pairOff(t)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "one")
	silent, err := net.Listen("tcp", beta.address)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	l := alpha.listener()
	run(t, l)
	waitSending(t, alpha, beta.id)
	release, err := alpha.st.MarkHeldRemoval(beta.id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	waitListener(t, "the lock to send to be let go", func() bool {
		unlock, ok, err := alpha.st.TryLockHeldSender(beta.id)
		if ok {
			unlock()
		}
		return err == nil && ok
	})
}

func TestRunWithNothingHeldAndNoAgentEnds(t *testing.T) {
	alpha, _ := pairOff(t)
	alpha.listen(t)
	run(t, alpha.listener()).wait(t)
	started := false
	l := alpha.listener()
	l.Start = func() error { started = true; return nil }
	if err := l.Wake(); err != nil || started {
		t.Errorf("Wake = %v, started %v; want nothing started", err, started)
	}
}

func TestRunTellsTheSenderOfARefusedMessage(t *testing.T) {
	alpha, beta := newSendNode(t, "alpha", "alpha1111"), newSendNode(t, "beta", "beta1111")
	alpha.pin(t, beta)
	beta.pin(t, alpha)
	alpha.register(t, "asker", os.Getpid())
	alpha.hold(t, beta, "for nobody")
	beta.on(t)
	run(t, alpha.listener())
	waitListener(t, "the refused message to leave the queue", func() bool { return heldCount(t, alpha.st, beta.id) == 0 })
	msgs, err := alpha.st.Messages("asker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Kind != envelope.KindUndeliverable {
		t.Errorf("asker got %+v, want one undeliverable notice", msgs)
	}
}

func TestRunCountsFromNowWhenTheLastAgentTimeIsInTheFuture(t *testing.T) {
	const hour = int64(time.Hour)
	for name, tc := range map[string]struct {
		onDisk  time.Duration // written before the process runs, from now
		setBack int64         // moves the clock while it runs
	}{
		"a future time on disk": {onDisk: 100 * time.Hour},
		"a clock set back":      {setBack: -10 * hour},
	} {
		t.Run(name, func(t *testing.T) {
			alpha, beta := pairOff(t)
			alpha.hold(t, beta, "one")
			var offset atomic.Int64
			l := alpha.listener()
			l.heldFor = time.Hour
			l.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
			l.noteAgent()
			if tc.onDisk != 0 {
				at := time.Now().Add(tc.onDisk).UTC().Format(time.RFC3339Nano)
				if err := os.WriteFile(l.lastAgentPath(), []byte(at), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := run(t, l)
			waitListener(t, "a try", func() bool { return logCount(l, "cannot reach") > 0 })
			offset.Add(tc.setBack)
			waitListener(t, "the time to be counted from now", func() bool {
				data, _ := os.ReadFile(l.lastAgentPath())
				at, err := time.Parse(time.RFC3339Nano, string(data))
				return err == nil && !at.After(l.clock())
			})
			offset.Add(2 * hour)
			r.wait(t)
		})
	}
}

func TestSenderNeverWaitsLongerThanTheLongestDelayAfterAClockSetBack(t *testing.T) {
	const longest = time.Second
	for name, tc := range map[string]struct {
		failedAfter time.Duration // when the try ended, after it started
		setBack     time.Duration // the next poll, after the try started
	}{
		"by less than a second":           {setBack: -500 * time.Millisecond},
		"by an hour":                      {setBack: -time.Hour},
		"back over the time a try lasted": {failedAfter: time.Hour, setBack: 100 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			s, p, queued := heldSender(t, longest, longest)
			start := time.Now()
			s.tick(p, queued, start)
			fail(t, s, start.Add(tc.failedAfter))
			back := start.Add(tc.setBack)
			s.tick(p, queued, back)
			if !trying(s) {
				s.tick(p, queued, back.Add(longest))
			}
			if !trying(s) {
				t.Fatalf("no try %v after the clock was set back", longest)
			}
			fail(t, s, back.Add(longest))
		})
	}
}

// heldSender returns a sender with one message held for a Peer that is off, for
// a test that calls tick and finish with its own times.
func heldSender(t *testing.T, first, longest time.Duration) (*sender, []machine.Peer, map[string]string) {
	t.Helper()
	alpha, beta := pairOff(t)
	alpha.hold(t, beta, "one")
	l := alpha.listener()
	l.retryFirst, l.retryMax = first, longest
	if err := os.MkdirAll(l.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	peers, queued, err := l.sendable()
	if err != nil || len(queued) != 1 {
		t.Fatalf("sendable = %v, %v; want one queue", queued, err)
	}
	return l.newSender(openLog(l.logPath(), l.clock), nil), peers, queued
}

// trying reports whether a try is under way.
func trying(s *sender) bool {
	for _, st := range s.peers {
		if st.cancel != nil {
			return true
		}
	}
	return false
}

// fail waits for the try under way and finishes it at now as one that did not
// reach the Peer.
func fail(t *testing.T, s *sender, now time.Time) {
	t.Helper()
	finishAs(t, s, deliver.HeldSend{Failed: &deliver.PeerResult{Err: errors.New("off")}}, now)
}

func finishAs(t *testing.T, s *sender, result deliver.HeldSend, now time.Time) {
	t.Helper()
	if !trying(s) {
		t.Fatal("no try is under way")
	}
	d := <-s.done
	s.finish(sendDone{id: d.id, result: result}, now)
}

func TestSenderDoublesTheDelayUpToTheLongestAndStartsOverOnceSent(t *testing.T) {
	const first = 100 * time.Millisecond
	s, p, queued := heldSender(t, first, 10*first)
	now := time.Now()
	s.tick(p, queued, now)
	off := &deliver.PeerResult{Err: errors.New("off")}
	for i, step := range []struct {
		sent  int // messages that got through before the try failed
		times time.Duration
	}{
		{0, 1}, {0, 2}, {0, 4}, {0, 8}, {0, 10}, {0, 10},
		{1, 1}, {0, 2},
	} {
		finishAs(t, s, deliver.HeldSend{Sent: step.sent, Failed: off}, now)
		due := now.Add(step.times * first)
		s.tick(p, queued, due.Add(-time.Millisecond))
		if trying(s) {
			t.Fatalf("try %d came before %d times the first delay", i+1, step.times)
		}
		now = due
		s.tick(p, queued, now)
		if !trying(s) {
			t.Fatalf("try %d did not come after %d times the first delay", i+1, step.times)
		}
	}
	fail(t, s, now)
}
