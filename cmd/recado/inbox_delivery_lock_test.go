package main

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type blockingStdout struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingStdout) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func TestInboxDoesNotHoldDeliveryLockWhilePrinting(t *testing.T) {
	a, _ := newTestApp(t, false)
	startSession(t, a, "worker")
	mustExec(t, a, "", "hook", "fake", "turn-start")
	t.Setenv("RECADO_ADDR", "asker")
	mustExec(t, a, "", "send", "worker", "waiting")

	out := &blockingStdout{started: make(chan struct{}), release: make(chan struct{})}
	root := newRootCmd(a)
	root.SetOut(out)
	root.SetErr(&strings.Builder{})
	root.SetArgs([]string{"inbox", "--as", "worker"})
	inboxDone := make(chan error, 1)
	go func() {
		inboxDone <- root.Execute()
	}()
	select {
	case <-out.started:
	case err := <-inboxDone:
		t.Fatalf("inbox returned before printing: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("inbox did not start printing")
	}

	sendDone := make(chan error, 1)
	go func() {
		_, err := exec(t, a, "", "send", "worker", "second")
		sendDone <- err
	}()
	select {
	case err := <-sendDone:
		if err != nil {
			close(out.release)
			<-inboxDone
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		close(out.release)
		<-inboxDone
		<-sendDone
		t.Fatal("send waited for inbox to stop reading")
	}
	close(out.release)
	if err := <-inboxDone; err != nil {
		t.Fatal(err)
	}
}
