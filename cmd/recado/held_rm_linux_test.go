package main

import (
	"os"
	osExec "os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// waitsForLock reports whether process pid is blocked taking a flock.
func waitsForLock(pid int) bool {
	data, err := os.ReadFile("/proc/locks")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(string(data), "\n"), func(line string) bool {
		f := strings.Fields(line)
		return len(f) > 5 && f[1] == "->" && f[5] == strconv.Itoa(pid)
	})
}

// heldForRm holds one message of each sender for a Peer that is off.
func heldForRm(t *testing.T, senders ...string) (alpha, beta *listenerNode, bed *listenerBed) {
	t.Helper()
	alpha = newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta = newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bed = newListenerBed(t, alpha)
	for _, sender := range senders {
		bed.register(sender, deadPID)
		mustNodeCLI(t, bed, sender, "send", "recado://beta/worker", "from "+sender)
	}
	return alpha, beta, bed
}

// startRmStoppedTelling runs machine rm and returns once it is stopped at
// telling sender, whose delivery lock the test holds until release.
func startRmStoppedTelling(t *testing.T, bed *listenerBed, before []string, sender string) (cmd *osExec.Cmd, release func()) {
	t.Helper()
	unlock, err := bed.st.LockDelivery(sender)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(unlock)
	t.Cleanup(release)
	cmd = bed.command(bed.bin, "machine", "rm", "beta")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	waitListenerFor(t, "rm to reach "+sender, func() bool {
		for _, id := range before {
			if len(storedMessages(t, bed, id)) == 0 {
				return false
			}
		}
		return waitsForLock(cmd.Process.Pid)
	})
	return cmd, release
}

func TestMachineRmKilledAtAnySenderCanBeRunAgain(t *testing.T) {
	senders := []string{"sender-a", "sender-b", "sender-c"}
	for i, stopped := range senders {
		t.Run(stopped, func(t *testing.T) {
			alpha, beta, bed := heldForRm(t, senders...)
			cmd, release := startRmStoppedTelling(t, bed, senders[:i], stopped)
			if unlock, ok, err := bed.st.TryLockHeldSender(beta.id); err != nil || ok {
				if ok {
					unlock()
				}
				t.Fatalf("lock to send while rm tells = %v, %v; want it held by rm", ok, err)
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			release()

			held, err := bed.st.HeldForPeer(beta.id)
			if err != nil {
				t.Fatal(err)
			}
			kept := map[string]bool{}
			for _, m := range held {
				kept[m.Envelope.From.Agent] = true
			}
			for _, sender := range senders {
				if !kept[sender] && len(storedMessages(t, bed, sender)) == 0 {
					t.Errorf("the message of %s is gone and it was not told", sender)
				}
			}
			if _, err := alpha.reg.LookupPeer("beta"); err != nil {
				t.Fatalf("beta after a killed rm: %v; want it there to run rm again", err)
			}

			mustNodeCLI(t, bed, "", "machine", "rm", "beta")
			if held, err := bed.st.ListHeld(); err != nil || len(held) != 0 {
				t.Errorf("held after the second rm = %+v, %v", held, err)
			}
			for _, sender := range senders {
				if len(storedMessages(t, bed, sender)) == 0 {
					t.Errorf("%s was not told", sender)
				}
			}
		})
	}
}

func TestMachineRmDropsAMessageSentWhileItRuns(t *testing.T) {
	_, _, bed := heldForRm(t, "sender-a")
	bed.register("late", deadPID)
	cmd, release := startRmStoppedTelling(t, bed, nil, "sender-a")
	mustNodeCLI(t, bed, "late", "send", "recado://beta/worker", "late")
	release()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if held, err := bed.st.ListHeld(); err != nil || len(held) != 0 {
		t.Errorf("held = %+v, %v; want none", held, err)
	}
	if msgs := storedMessages(t, bed, "late"); len(msgs) != 1 || msgs[0].Envelope.Kind != envelope.KindUndeliverable {
		t.Errorf("late mailbox = %+v, want one undeliverable notice", msgs)
	}
}

func TestMachineRmStopsSendsFromDeliveringWhatItDrops(t *testing.T) {
	alpha, beta, bed := heldForRm(t)
	beta.pin(alpha)
	bed.noSender()
	bed.register("sender-a", deadPID)
	mustNodeCLI(t, bed, "sender-a", "send", "recado://beta/worker", "from sender-a")
	betaBed := newListenerBed(t, beta)
	betaBed.register("worker", os.Getpid())
	startPeerListener(t, betaBed)
	bed.register("early", deadPID)
	bed.register("late", deadPID)
	rm, release := startRmStoppedTelling(t, bed, nil, "sender-a")

	// This send gives up waiting while rm is still at work.
	_, out := mustNodeCLI(t, bed, "early", "send", "recado://beta/worker", "early")
	if !strings.Contains(out, "held for machine") {
		t.Errorf("early send = %q, want held", out)
	}
	// This one still waits when rm drops its message.
	late := bed.command(bed.bin, "send", "recado://beta/worker", "late")
	late.Env = envWith(bed.env, map[string]string{"RECADO_ADDR": "late"})
	var lateOut strings.Builder
	late.Stdout, late.Stderr = &lateOut, &lateOut
	if err := late.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = late.Process.Kill() })
	waitListenerFor(t, "the late message to be saved", func() bool {
		held, err := bed.st.HeldForPeer(beta.id)
		return err == nil && slices.ContainsFunc(held, func(m store.HeldMessage) bool {
			return m.Envelope.Body == "late"
		})
	})
	release()
	if err := rm.Wait(); err != nil {
		t.Fatal(err)
	}
	err := late.Wait()
	if got := lateOut.String(); err == nil || !strings.Contains(got, "dropped") || !strings.Contains(got, `"beta"`) || strings.Contains(got, "held for machine") {
		t.Errorf("late send = %v, %q; want it told of the drop for beta", err, got)
	}
	if msgs := storedMessages(t, bed, "late"); len(msgs) != 0 {
		t.Errorf("late mailbox = %+v, want none: its command was told", msgs)
	}
	if msgs := storedMessages(t, betaBed, "worker"); len(msgs) != 0 {
		t.Errorf("beta received %+v; want nothing that was dropped", msgs)
	}
	for _, sender := range []string{"sender-a", "early"} {
		if msgs := storedMessages(t, bed, sender); len(msgs) != 1 || msgs[0].Envelope.Kind != envelope.KindUndeliverable {
			t.Errorf("%s mailbox = %+v, want one undeliverable notice", sender, msgs)
		}
	}
}
