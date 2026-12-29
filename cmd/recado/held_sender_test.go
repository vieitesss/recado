package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// heldAndUnanswered queues a message with nobody sending it, for a beta that
// stores it and does not answer until answer is called.
func heldAndUnanswered(t *testing.T) (bedA, bedB *listenerBed, stored <-chan struct{}, answer func()) {
	t.Helper()
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	beta.pin(alpha)
	bedB = newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	address, stored, answer := startStoringThenBlockingPeer(t, beta)
	beta.listen = address
	alpha.pin(beta)
	bedA = newListenerBed(t, alpha)
	env, err := envelope.New(addr.Local("asker"), addr.Address{Machine: "beta", Agent: "worker"}, envelope.KindMessage, "held", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := bedA.st.EnqueueHeld(beta.id, env, time.Now()); err != nil {
		t.Fatal(err)
	}
	return bedA, bedB, stored, answer
}

func waitSentOnce(t *testing.T, bedA, bedB *listenerBed) {
	t.Helper()
	waitListenerFor(t, "the message to leave the queue", func() bool {
		held, err := bedA.st.HeldForPeer(bedB.node.id)
		return err == nil && len(held) == 0
	})
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 || msgs[0].Envelope.Body != "held" {
		t.Errorf("beta worker mailbox = %+v, want the message once", msgs)
	}
}

func waitStored(t *testing.T, stored <-chan struct{}) {
	t.Helper()
	select {
	case <-stored:
	case <-time.After(listenerWait):
		t.Fatal("beta did not get the message")
	}
}

func TestPeerListenerKilledWhileSendingIsFollowedByOneThatSends(t *testing.T) {
	bedA, bedB, stored, answer := heldAndUnanswered(t)
	old := bedA.startListener(bedA.bin)
	waitStored(t, stored)
	if err := syscall.Kill(old.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-old.done
	answer()
	bedA.startListener(bedA.bin)
	waitSentOnce(t, bedA, bedB)
}

func TestSetupReplacesPeerListenerWhileItSends(t *testing.T) {
	bedA, bedB, stored, answer := heldAndUnanswered(t)
	oldBin := bedA.copyBinary("old")
	newBin := bedA.copyBinary("new")
	stopAtCleanup(t, newBin) // the listener setup starts
	old := bedA.startListener(oldBin)
	waitStored(t, stored)
	out := bedA.run(newBin, "skill", "setup")
	if !strings.Contains(out, "Peer listener") || strings.Contains(out, "warning") {
		t.Errorf("setup output, want the Peer listener replaced:\n%s", out)
	}
	waitForPIDGone(t, old.cmd.Process.Pid)
	answer()
	waitSentOnce(t, bedA, bedB)
}

func TestSendThatIsHeldStartsAProcessThatDeliversIt(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	stopAtCleanup(t, bedA.bin)
	bedA.register("asker", deadPID)
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "held")
	startPeerListener(t, bedB)
	waitSentOnce(t, bedA, bedB)
	waitListenerFor(t, "the sending process to end", func() bool {
		return len(processesRunning(t, bedA.bin+" peer-listener")) == 0
	})
}

func TestOutboxSaysAMessageForAnOldPermanentIDIsNotSent(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bed := newListenerBed(t, alpha)
	stopAtCleanup(t, bed.bin)
	bed.register("asker", deadPID)
	mustNodeCLI(t, bed, "asker", "send", "recado://beta/worker", "one")
	mustNodeCLI(t, bed, "asker", "send", "recado+upstream://beta1111/worker", "two")
	beta.id = "beta2222"
	alpha.pin(beta)
	out, _ := mustNodeCLI(t, bed, "", "outbox")
	for _, want := range []string{
		`machine "beta" is now pinned with another permanent id, so this message is not sent`,
		`no machine is pinned with permanent id "beta1111", so this message is not sent`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("outbox = %q, want %q", out, want)
		}
	}
}
