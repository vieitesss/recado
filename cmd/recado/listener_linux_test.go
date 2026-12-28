package main

import (
	"context"
	"fmt"
	"os"
	osExec "os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

// A session start resumes a listener left stopped by a killed setup and starts
// no second listener beside it.
func TestSessionStartThawsPausedPeerListener(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	pid := bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	waitListenerFor(t, "the listener to stop", func() bool { return processStopped(pid) })
	freeze := strings.TrimSuffix(receiver.lockPath(), ".lock") + ".freeze"
	if err := os.WriteFile(freeze, []byte(fmt.Sprintf("%d %s\n", pid, store.ProcessStartID(pid))), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hook := osExec.CommandContext(ctx, bed.bin, "hook", "claude", "session-start")
	hook.Env = envWith(bed.env, map[string]string{
		"RECADO_ADDR": "starter",
		"RECADO_PID":  strconv.Itoa(os.Getpid()),
	})
	if out, err := hook.CombinedOutput(); err != nil {
		t.Fatalf("session start: %v: %s", err, out)
	}

	deadline := time.Now().Add(5 * time.Second)
	for processStopped(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if processStopped(pid) {
		t.Fatal("the paused listener was not resumed by the session start")
	}
	if _, err := os.Stat(freeze); !os.IsNotExist(err) {
		t.Errorf("the freeze mark survived the session start: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if proc.exited() {
		t.Fatal("the resumed listener ended")
	}
	if got := recordedPID(receiver.lockPath()); got != pid {
		t.Fatalf("recorded listener PID = %d, want the resumed %d", got, pid)
	}
	bed.waitListening(receiver.listen)
	res := bed.send(sender, receiver, "worker", "after resume", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after resume = %+v, want Stored", res)
	}
}
