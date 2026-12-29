package deliver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// countHeldReads counts how often each held message file is read.
func countHeldReads(t *testing.T) map[string]int {
	t.Helper()
	reads := map[string]int{}
	store.HeldRead = func(path string) { reads[filepath.Base(path)]++ }
	t.Cleanup(func() { store.HeldRead = nil })
	return reads
}

func enqueueHeld(t *testing.T, f *fixture, n int) {
	t.Helper()
	for i := range n {
		env := peerEnvelope(t, "recado://beta/worker", false)
		env.Body = fmt.Sprintf("body-%03d", i)
		if err := f.st.EnqueueHeld("beta1111", env, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPeerDrainReadsEachHeldMessageOnce(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.PeerSendWindow = time.Minute
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		return PeerResult{Outcome: PeerStored}
	}
	enqueueHeld(t, f, 100)
	reads := countHeldReads(t)
	res, err := f.svc.Send(peerEnvelope(t, "recado://beta/worker", false), nil)
	if err != nil || res.Held {
		t.Fatalf("Send = %+v, %v; want the queue drained", res, err)
	}
	if len(reads) != 101 {
		t.Errorf("read %d files, want all 101", len(reads))
	}
	for name, n := range reads {
		if n != 1 {
			t.Errorf("%s was read %d times, want once", name, n)
		}
	}
}

func TestPeerHeldReportReadsOnlyTheMessageSent(t *testing.T) {
	for name, send := range map[string]PeerSenderContext{
		"not sent": func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
			return PeerResult{Outcome: PeerNotSent, Err: errors.New("unreachable")}
		},
		"timed out": func(ctx context.Context, _ machine.Peer, _ envelope.Envelope) PeerResult {
			<-ctx.Done()
			return PeerResult{Outcome: PeerStored}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, false)
			f.svc.Machines = peerRegistry(t, "beta")
			f.svc.PeerSendWindow = 50 * time.Millisecond
			f.svc.SendPeerContext = send
			enqueueHeld(t, f, 20)
			reads := countHeldReads(t)
			res, err := f.svc.Send(peerEnvelope(t, "recado://beta/worker", false), nil)
			if err != nil || !res.Held {
				t.Fatalf("Send = %+v, %v; want held", res, err)
			}
			if len(reads) != 1 {
				t.Errorf("read %v, want only the message at the head", reads)
			}
		})
	}
}

func TestPeerWaitingSenderReadsNoHeldMessage(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.PeerSendWindow = 50 * time.Millisecond
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("sent although another process holds the drain lock")
		return PeerResult{}
	}
	release, ok, err := f.st.TryLockHeldSender("beta1111")
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}
	defer release()
	enqueueHeld(t, f, 20)
	if err := f.st.UpdateHeldError("beta1111", heldIDs(t, f)[0], "head failed", time.Now()); err != nil {
		t.Fatal(err)
	}
	reads := countHeldReads(t)
	res, err := f.svc.Send(peerEnvelope(t, "recado://beta/worker", false), nil)
	if err != nil || !res.Held || res.HeldReason != "head failed" {
		t.Fatalf("Send = %+v, %v; want held with the head's error", res, err)
	}
	if len(reads) != 0 {
		t.Errorf("read %v, want no message file", reads)
	}
}

func heldIDs(t *testing.T, f *fixture) []string {
	t.Helper()
	msgs, err := f.st.HeldForPeer("beta1111")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range msgs {
		ids = append(ids, m.Envelope.ID)
	}
	return ids
}

// slowPush holds every push until release is closed.
type slowPush struct {
	harness.Harness
	pushing chan struct{}
	release chan struct{}
}

func (h slowPush) Push(agent store.Agent, msg harness.Outgoing) error {
	h.pushing <- struct{}{}
	<-h.release
	return h.Harness.Push(agent, msg)
}

func TestPeerRefusalNoticeLeavesTheQueueUnlocked(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.register(t, "manager", os.Getpid(), store.AgentIdle)
	slow := slowPush{Harness: f.fake, pushing: make(chan struct{}, 1), release: make(chan struct{})}
	f.svc.Harnesses = harness.Set{slow}
	f.svc.SendPeerContext = func(_ context.Context, _ machine.Peer, env envelope.Envelope) PeerResult {
		if env.Body == "body-000" {
			return PeerResult{Outcome: PeerRefused, Reason: "no such agent"}
		}
		return PeerResult{Outcome: PeerStored}
	}
	enqueueHeld(t, f, 1)
	refused := heldIDs(t, f)[0]
	sent := make(chan error, 1)
	env := peerEnvelope(t, "recado://beta/worker", false)
	env.From = addr.Local("other")
	go func() {
		_, err := f.svc.Send(env, nil)
		sent <- err
	}()
	select {
	case <-slow.pushing:
	case <-time.After(5 * time.Second):
		t.Fatal("the sender was not told")
	}
	listed := make(chan []string, 1)
	go func() { listed <- heldIDs(t, f) }()
	select {
	case ids := <-listed:
		// Told first, removed after.
		if len(ids) == 0 || ids[0] != refused {
			t.Errorf("held while telling = %v, want %s still first", ids, refused)
		}
	case <-time.After(2 * time.Second):
		t.Error("the queue stayed locked while its sender was told")
	}
	close(slow.release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
