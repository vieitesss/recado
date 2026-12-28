package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

func runNodeCLIStreams(t *testing.T, bed *listenerBed, who string, args ...string) (string, string, error) {
	t.Helper()
	cmd := bed.command(bed.bin, args...)
	if who != "" {
		cmd.Env = envWith(bed.env, map[string]string{"RECADO_ADDR": who})
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

func mustNodeCLI(t *testing.T, bed *listenerBed, who string, args ...string) (string, string) {
	t.Helper()
	out, errOut, err := runNodeCLIStreams(t, bed, who, args...)
	if err != nil {
		t.Fatalf("recado %v: %v: stdout=%q stderr=%q", args, err, out, errOut)
	}
	return out, errOut
}

func startPeerListener(t *testing.T, bed *listenerBed) *runningListener {
	t.Helper()
	p := bed.startListener(bed.bin)
	bed.waitRunning(p)
	bed.waitListening(bed.node.listen)
	return p
}

type blockingResponseWriter struct {
	http.ResponseWriter
	stored  chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *blockingResponseWriter) WriteHeader(int) {}

func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		close(w.stored)
		<-w.release
	})
	return w.ResponseWriter.Write(p)
}

func (w *blockingResponseWriter) Flush() {}

// startStoringThenBlockingPeer accepts one message into node's state and holds
// the response until release is closed.
func startStoringThenBlockingPeer(t *testing.T, node *listenerNode) (address string, stored <-chan struct{}, unblock func()) {
	t.Helper()
	st, err := store.Open(node.state)
	if err != nil {
		t.Fatal(err)
	}
	service := &deliver.Service{
		Store:     st,
		Harnesses: harness.Set{&harness.Fake{Dir: t.TempDir()}},
		Machines:  node.reg,
		SendPeer:  peer.Sender(node.reg),
	}
	real := &peer.Server{Service: service, Machines: node.reg, Key: node.key}
	storedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	unblock = func() { releaseOnce.Do(func() { close(releaseCh) }) }
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		real.ServeHTTP(&blockingResponseWriter{ResponseWriter: w, stored: storedCh, release: releaseCh}, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, real.TLSConfig())
	srv := &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() {
		unblock()
		_ = srv.Close()
		<-done
	})
	return ln.Addr().String(), storedCh, unblock
}

func TestHeldQueueDeliversInOrderOncePeerIsBack(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())

	var ids []string
	for _, body := range []string{"first", "second", "third"} {
		out, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", body, "--json")
		if !strings.Contains(errOut, "held for machine") || !strings.Contains(errOut, `"beta"`) {
			t.Errorf("send %s stderr = %q, want held for beta", body, errOut)
		}
		sent := decode[sent](t, out)
		if sent.State != "held" || sent.ID == "" {
			t.Errorf("send %s = %+v, want held with an id", body, sent)
		}
		ids = append(ids, sent.ID)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Fatalf("off Peer stored %+v", msgs)
	}
	held, err := bedA.st.HeldForPeer(beta.id)
	if err != nil || len(held) != 3 || held[0].Envelope.ID != ids[0] || held[1].Envelope.ID != ids[1] || held[2].Envelope.ID != ids[2] {
		t.Fatalf("held queue = %+v, %v; want %v in order", held, err, ids)
	}

	startPeerListener(t, bedB)
	out, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "fourth", "--json")
	if strings.Contains(errOut, "held for machine") {
		t.Errorf("send to a live Peer still said held: %q", errOut)
	}
	trigger := decode[sent](t, out)
	if trigger.State != "" {
		t.Errorf("live send state = %q, want empty", trigger.State)
	}
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 4 {
		t.Fatalf("beta worker mailbox has %d messages, want 4: %+v", len(msgs), msgs)
	}
	for i, want := range []string{"first", "second", "third", "fourth"} {
		if msgs[i].Envelope.Body != want {
			t.Errorf("message %d body = %q, want %q", i, msgs[i].Envelope.Body, want)
		}
	}
	if got, err := bedA.st.HeldForPeer(beta.id); err != nil || len(got) != 0 {
		t.Errorf("held queue = %+v, %v; want empty", got, err)
	}
	assertNoRelayFor(t, alpha)
}

func TestHeldQueueTwoSendsAtOnce(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	startPeerListener(t, bedB)

	type result struct {
		who, out, errOut string
		err              error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for i, who := range []string{"sender-one", "sender-two"} {
		go func(i int, who string) {
			<-start
			out, errOut, err := runNodeCLIStreams(t, bedA, who, "send", "recado://beta/worker", fmt.Sprintf("body-%d", i), "--json")
			results <- result{who: who, out: out, errOut: errOut, err: err}
		}(i, who)
	}
	close(start)
	byID := map[string]string{}
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Errorf("%s: %v: stdout=%q stderr=%q", r.who, r.err, r.out, r.errOut)
			continue
		}
		if strings.Contains(r.errOut, "held for machine") {
			t.Errorf("%s reported held: %q", r.who, r.errOut)
		}
		sent := decode[sent](t, r.out)
		byID[sent.ID] = r.who
	}
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 {
		t.Fatalf("beta worker mailbox has %d messages, want 2: %+v", len(msgs), msgs)
	}
	seen := map[string]bool{}
	for _, m := range msgs {
		if seen[m.Envelope.ID] || byID[m.Envelope.ID] == "" {
			t.Errorf("stored message %s wrongly repeated or unknown", m.Envelope.ID)
		}
		seen[m.Envelope.ID] = true
	}
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty", held, err)
	}
}

func TestHeldMessageSurvivesKillAfterSave(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())

	st, err := store.Open(alpha.state)
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := st.TryLockHeldSender(beta.id)
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}

	cmd := bedA.command(bedA.bin, "send", "recado://beta/worker", "saved-before-kill", "--json")
	cmd.Env = envWith(bedA.env, map[string]string{"RECADO_ADDR": "asker"})
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitListenerFor(t, "the message to be saved on disk", func() bool {
		held, err := st.HeldForPeer(beta.id)
		return err == nil && len(held) == 1
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	release()

	startPeerListener(t, bedB)
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "trigger", "--json")
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 || msgs[0].Envelope.Body != "saved-before-kill" || msgs[1].Envelope.Body != "trigger" {
		t.Fatalf("beta worker mailbox = %+v, want the saved message then the trigger", msgs)
	}
	if held, err := st.HeldForPeer(beta.id); err != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty", held, err)
	}
}

func TestHeldMessageSurvivesKillDuringRequest(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())

	addr, stored, unblock := startStoringThenBlockingPeer(t, beta)
	pointPeerAt(t, alpha, "beta", addr)
	cmd := bedA.command(bedA.bin, "send", "recado://beta/worker", "in-flight", "--json")
	cmd.Env = envWith(bedA.env, map[string]string{"RECADO_ADDR": "asker"})
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stored:
	case <-time.After(listenerWait):
		t.Fatal("the peer never received the request")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	unblock()
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 || msgs[0].Envelope.Body != "in-flight" {
		t.Fatalf("beta worker mailbox = %+v, want the in-flight message once", msgs)
	}
	held, err := bedA.st.HeldForPeer(beta.id)
	if err != nil || len(held) != 1 || held[0].Envelope.Body != "in-flight" {
		t.Fatalf("alpha held queue = %+v, %v; want the in-flight message", held, err)
	}

	pointPeerAt(t, alpha, "beta", beta.listen)
	startPeerListener(t, bedB)
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "trigger", "--json")
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 || msgs[0].Envelope.Body != "in-flight" || msgs[1].Envelope.Body != "trigger" {
		t.Fatalf("beta worker mailbox = %+v, want the message once and the trigger", msgs)
	}
}

func TestHeldLostAnswerStaysAndNextSendDeliversOnce(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	drop := startDroppingPeer(t, beta, 2)
	pointPeerAt(t, alpha, "beta", drop.addr)

	out, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "lost-answer", "--json")
	if !strings.Contains(errOut, "held for machine") || strings.Contains(errOut, "cannot tell") {
		t.Errorf("stderr = %q, want held without uncertainty", errOut)
	}
	sent := decode[sent](t, out)
	if sent.State != "held" {
		t.Errorf("sent = %+v, want state held", sent)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 || msgs[0].Envelope.ID != sent.ID {
		t.Fatalf("beta worker mailbox = %+v, want %s once", msgs, sent.ID)
	}
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 1 || held[0].Envelope.ID != sent.ID {
		t.Fatalf("held queue = %+v, %v; want %s", held, err, sent.ID)
	}

	pointPeerAt(t, alpha, "beta", beta.listen)
	startPeerListener(t, bedB)
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "next", "--json")
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 || msgs[0].Envelope.ID != sent.ID || msgs[0].Envelope.Body != "lost-answer" || msgs[1].Envelope.Body != "next" {
		t.Fatalf("beta worker mailbox = %+v, want the lost-answer message once and next", msgs)
	}
}

func TestHeldRefusalInMiddleOfQueueNotifiesOtherSender(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedA.register("first-sender", deadPID)
	bedA.register("second-sender", deadPID)
	bedB.register("worker", os.Getpid())

	firstOut, _ := mustNodeCLI(t, bedA, "first-sender", "send", "recado://beta/nobody", "will-be-refused", "--json")
	firstID := decode[sent](t, firstOut).ID
	mustNodeCLI(t, bedA, "second-sender", "send", "recado://beta/worker", "before", "--json")
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 2 {
		t.Fatalf("held queue = %+v, %v; want 2 messages", held, err)
	}

	startPeerListener(t, bedB)
	out, errOut := mustNodeCLI(t, bedA, "second-sender", "send", "recado://beta/worker", "own", "--json")
	if strings.Contains(errOut, "held for machine") {
		t.Errorf("own message to worker was held: %q", errOut)
	}
	if sent := decode[sent](t, out); sent.State != "" {
		t.Errorf("own sent = %+v, want delivered as today", sent)
	}
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 || msgs[0].Envelope.Body != "before" || msgs[1].Envelope.Body != "own" {
		t.Fatalf("beta worker mailbox = %+v, want before then own", msgs)
	}
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty after refusal and deliveries", held, err)
	}
	notices := storedMessages(t, bedA, "first-sender")
	if len(notices) != 1 || notices[0].Envelope.Kind != envelope.KindUndeliverable {
		t.Fatalf("first-sender mailbox = %+v, want one undeliverable notice", notices)
	}
	notice := notices[0].Envelope
	if !strings.Contains(notice.Body, firstID) || !strings.Contains(notice.Body, "recado://beta/nobody") || !strings.Contains(notice.Body, "unknown agent") {
		t.Errorf("notice body = %q, want message %s, recipient and reason", notice.Body, firstID)
	}
	if got := storedMessages(t, bedA, "second-sender"); len(got) != 0 {
		t.Errorf("second-sender got unexpected mail: %+v", got)
	}
}

func TestHeldOwnRefusalFailsImmediatelyWithoutNotice(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedA.register("own-sender", deadPID)
	bedB.register("worker", os.Getpid())
	mustNodeCLI(t, bedA, "other-sender", "send", "recado://beta/worker", "queued-first", "--json")
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 1 {
		t.Fatalf("held queue = %+v, %v; want the queued message", held, err)
	}
	startPeerListener(t, bedB)

	_, errOut, err := runNodeCLIStreams(t, bedA, "own-sender", "send", "recado://beta/nobody", "refused", "--json")
	if err == nil {
		t.Fatalf("own refusal succeeded: stderr=%q", errOut)
	}
	if lines := strings.Split(strings.TrimSpace(errOut), "\n"); len(lines) != 1 {
		t.Errorf("own refusal stderr has %d lines: %q", len(lines), errOut)
	}
	for _, want := range []string{`machine "beta"`, "refused", "unknown agent"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("own refusal stderr %q lacks %q", errOut, want)
		}
	}
	if held, herr := bedA.st.HeldForPeer(beta.id); herr != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty after own refusal", held, herr)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 || msgs[0].Envelope.Body != "queued-first" {
		t.Errorf("beta worker mailbox = %+v, want the queued message delivered before the refusal", msgs)
	}
	if msgs := storedMessages(t, bedA, "own-sender"); len(msgs) != 0 {
		t.Errorf("own-sender got a notice despite the waiting command: %+v", msgs)
	}
}

func TestHeldWrongKeyPutRight(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	p, err := alpha.reg.LookupPeer("beta")
	if err != nil {
		t.Fatal(err)
	}
	p.Key = alpha.key.Fingerprint()
	if err := alpha.reg.SetPeer(p); err != nil {
		t.Fatal(err)
	}
	startPeerListener(t, bedB)

	_, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "before", "--json")
	if !strings.Contains(errOut, "held for machine") || !strings.Contains(errOut, "recado machine add") {
		t.Errorf("wrong-key stderr = %q, want held with machine add advice", errOut)
	}
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 1 {
		t.Fatalf("held queue = %+v, %v; want 1 message after wrong key", held, err)
	}

	alpha.pin(beta)
	_, errOut = mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "after", "--json")
	if strings.Contains(errOut, "held for machine") {
		t.Errorf("fixed-key send still held: %q", errOut)
	}
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 2 || msgs[0].Envelope.Body != "before" || msgs[1].Envelope.Body != "after" {
		t.Fatalf("beta worker mailbox = %+v, want before then after", msgs)
	}
}

func TestHeldDamagedEntryIsSetAsideAndReported(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "one", "--json")
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "two", "--json")

	queueDir := filepath.Join(alpha.state, "held", beta.id, "queue")
	broken := "{not a held message\n"
	damagedName := "00000000000000000000-damaged"
	damagedPath := filepath.Join(queueDir, damagedName)
	if err := os.WriteFile(damagedPath, []byte(broken), store.FileMode); err != nil {
		t.Fatal(err)
	}

	out, errOut, err := runNodeCLIStreams(t, bedA, "", "outbox", "--json")
	if err != nil {
		t.Fatalf("outbox: %v: stdout=%q stderr=%q", err, out, errOut)
	}
	if !strings.Contains(errOut, "damaged entry set aside") || !strings.Contains(errOut, "held/beta1111/queue/"+damagedName) {
		t.Errorf("stderr = %q, want the damaged entry reported", errOut)
	}
	var listed struct {
		Held []heldOutboxView `json:"held"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("outbox --json = %q: %v", out, err)
	}
	if len(listed.Held) != 2 || listed.Held[0].LastError == "" {
		t.Errorf("outbox held = %+v, want the two valid entries", listed.Held)
	}
	aside, err := os.ReadFile(filepath.Join(alpha.state, "held", beta.id, "damaged", damagedName))
	if err != nil || !strings.Contains(string(aside), broken) {
		t.Errorf("damaged file = %q, %v; want the broken entry set aside", aside, err)
	}

	startPeerListener(t, bedB)
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "three", "--json")
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 3 || msgs[0].Envelope.Body != "one" || msgs[1].Envelope.Body != "two" || msgs[2].Envelope.Body != "three" {
		t.Fatalf("beta worker mailbox = %+v, want one, two, three", msgs)
	}
}

func TestHeldOutboxListsMessagesWithFields(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	firstOut, _ := mustNodeCLI(t, bedA, "sender-a", "send", "recado://beta/worker", "one", "--json")
	secondOut, _ := mustNodeCLI(t, bedA, "sender-b", "send", "recado://beta/worker", "two", "--json")
	firstID := decode[sent](t, firstOut).ID
	secondID := decode[sent](t, secondOut).ID

	out, _ := mustNodeCLI(t, bedA, "", "outbox", "--json")
	var listed struct {
		Held []heldOutboxView `json:"held"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("outbox --json = %q: %v", out, err)
	}
	if len(listed.Held) != 2 {
		t.Fatalf("outbox held = %+v, want 2", listed.Held)
	}
	if listed.Held[0].ID != firstID || listed.Held[1].ID != secondID {
		t.Errorf("outbox ids = %q, %q; want %q, %q", listed.Held[0].ID, listed.Held[1].ID, firstID, secondID)
	}
	want := []struct{ sender, recipient string }{
		{"recado://local/sender-a", "recado://beta/worker"},
		{"recado://local/sender-b", "recado://beta/worker"},
	}
	for i, v := range listed.Held {
		if v.Sender != want[i].sender || v.Recipient != want[i].recipient {
			t.Errorf("held[%d] = %+v, want sender %s recipient %s", i, v, want[i].sender, want[i].recipient)
		}
		if v.Age == "" || !strings.HasSuffix(v.Age, "s") {
			t.Errorf("held[%d].Age = %q, want a duration", i, v.Age)
		}
		if !strings.Contains(v.LastError, "unreachable") {
			t.Errorf("held[%d].LastError = %q, want unreachable", i, v.LastError)
		}
	}

	table, _ := mustNodeCLI(t, bedA, "", "outbox")
	for _, wantText := range []string{"ID", "SENDER", "RECIPIENT", "AGE", "LAST ERROR", firstID, "recado://local/sender-a", "recado://beta/worker", "unreachable"} {
		if !strings.Contains(table, wantText) {
			t.Errorf("outbox table lacks %q:\n%s", wantText, table)
		}
	}
}

func TestMachineRmDropsHeldMessagesAndNotifiesSenders(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	bedA.register("sender-a", deadPID)
	bedA.register("sender-b", deadPID)
	firstOut, _ := mustNodeCLI(t, bedA, "sender-a", "send", "recado://beta/worker", "one", "--json")
	secondOut, _ := mustNodeCLI(t, bedA, "sender-b", "send", "recado://beta/worker", "two", "--json")
	firstID := decode[sent](t, firstOut).ID
	secondID := decode[sent](t, secondOut).ID

	out, errOut, err := runNodeCLIStreams(t, bedA, "", "machine", "rm", "beta")
	if err != nil {
		t.Fatalf("machine rm beta: %v: stdout=%q stderr=%q", err, out, errOut)
	}
	if !strings.Contains(errOut, "dropped 2 held messages") || !strings.Contains(errOut, `machine "beta"`) {
		t.Errorf("machine rm stderr = %q, want dropped 2 held messages for beta", errOut)
	}
	if _, err := alpha.reg.LookupPeer("beta"); !errors.Is(err, machine.ErrUnknownPeer) {
		t.Errorf("beta is still a Peer: %v", err)
	}
	if held, herr := bedA.st.ListHeld(); herr != nil || len(held) != 0 {
		t.Errorf("held messages remain = %+v, %v", held, herr)
	}
	for agent, id := range map[string]string{"sender-a": firstID, "sender-b": secondID} {
		msgs := storedMessages(t, bedA, agent)
		if len(msgs) != 1 || msgs[0].Envelope.Kind != envelope.KindUndeliverable {
			t.Fatalf("%s mailbox = %+v, want one undeliverable notice", agent, msgs)
		}
		if body := msgs[0].Envelope.Body; !strings.Contains(body, id) || !strings.Contains(body, `machine "beta" was removed`) {
			t.Errorf("%s notice body = %q, want message %s and removal reason", agent, body, id)
		}
	}
}

func TestHeldQueueDelivers100MessagesFromDifferentAgents(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())

	const count = 100
	ids := make([]string, count)
	for i := range count {
		out, errOut := mustNodeCLI(t, bedA, fmt.Sprintf("sender-%03d", i), "send", "recado://beta/worker", fmt.Sprintf("body-%03d", i), "--json")
		if !strings.Contains(errOut, "held for machine") {
			t.Fatalf("send %d stderr = %q, want held", i, errOut)
		}
		ids[i] = decode[sent](t, out).ID
	}
	held, err := bedA.st.HeldForPeer(beta.id)
	if err != nil || len(held) != count {
		t.Fatalf("held queue has %d messages, %v; want %d", len(held), err, count)
	}

	startPeerListener(t, bedB)
	mustNodeCLI(t, bedA, "trigger-sender", "send", "recado://beta/worker", "trigger", "--json")
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != count+1 {
		t.Fatalf("beta worker mailbox has %d messages, want %d", len(msgs), count+1)
	}
	for i := range count {
		if msgs[i].Envelope.ID != ids[i] || msgs[i].Envelope.Body != fmt.Sprintf("body-%03d", i) {
			t.Fatalf("message %d = %+v, want id %s body body-%03d", i, msgs[i].Envelope, ids[i], i)
		}
		wantFrom := fmt.Sprintf("recado://alpha/sender-%03d", i)
		if got := msgs[i].Envelope.From.String(); got != wantFrom {
			t.Errorf("message %d from = %s, want %s", i, got, wantFrom)
		}
	}
	if msgs[count].Envelope.Body != "trigger" {
		t.Errorf("last message = %+v, want trigger", msgs[count].Envelope)
	}
	if held, err := bedA.st.HeldForPeer(beta.id); err != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty", held, err)
	}
}

func TestHeldLockErrorAfterSaveExitsZeroHeld(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	if err := os.MkdirAll(filepath.Join(alpha.state, "held", beta.id, "drain.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "saved", "--json")
	if !strings.Contains(errOut, "held for machine") || !strings.Contains(errOut, `"beta"`) {
		t.Errorf("stderr = %q, want held for beta", errOut)
	}
	if sent := decode[sent](t, out); sent.State != "held" || sent.ID == "" {
		t.Errorf("sent = %+v, want held with an id", sent)
	}
}

func TestMachineRmWhileSendWaitsReportsDropped(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	bedA.register("asker", deadPID)
	release, ok, err := bedA.st.TryLockHeldSender(beta.id)
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}
	defer release()
	cmd := bedA.command(bedA.bin, "send", "recado://beta/worker", "waiting", "--json")
	cmd.Env = envWith(bedA.env, map[string]string{"RECADO_ADDR": "asker"})
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitListenerFor(t, "the message to be saved on disk", func() bool {
		held, err := bedA.st.HeldForPeer(beta.id)
		return err == nil && len(held) == 1
	})
	rmOut, rmErrOut, rmErr := runNodeCLIStreams(t, bedA, "", "machine", "rm", "beta")
	if rmErr != nil {
		t.Fatalf("machine rm beta: %v: stdout=%q stderr=%q", rmErr, rmOut, rmErrOut)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("send succeeded: stdout=%q stderr=%q, want dropped error exit 1", out.String(), errOut.String())
		}
		if !strings.Contains(errOut.String(), "dropped") || !strings.Contains(errOut.String(), `"beta"`) {
			t.Errorf("stderr = %q, want the dropped message reported for beta", errOut.String())
		}
		if strings.Contains(errOut.String(), "held for machine") {
			t.Errorf("stderr = %q, still reports held after machine rm", errOut.String())
		}
		if msgs := storedMessages(t, bedA, "asker"); len(msgs) != 0 {
			t.Errorf("asker mailbox = %+v, want none: its command was told", msgs)
		}
	case <-time.After(listenerWait):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("send did not return after machine rm dropped its message")
	}
}

func TestMachineRmKeepsTheMachineWhenAHeldMessageCannotBeDropped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission test needs a non-root user")
	}
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bed := newListenerBed(t, alpha)
	bed.register("asker", deadPID)
	mustNodeCLI(t, bed, "asker", "send", "recado://beta/worker", "one")
	entries, err := filepath.Glob(filepath.Join(alpha.state, "held", beta.id, "queue", "*"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("queue files = %v, %v; want one", entries, err)
	}
	if err := os.Chmod(entries[0], 0); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := runNodeCLIStreams(t, bed, "", "machine", "rm", "beta"); err == nil || !strings.Contains(errOut, "was not removed") {
		t.Errorf("rm = %v, stderr %q; want it to fail and keep the machine", err, errOut)
	}
	if _, err := alpha.reg.LookupPeer("beta"); err != nil {
		t.Fatalf("beta after the failed rm: %v", err)
	}
	if err := os.Chmod(entries[0], store.FileMode); err != nil {
		t.Fatal(err)
	}
	mustNodeCLI(t, bed, "", "machine", "rm", "beta")
	if msgs := storedMessages(t, bed, "asker"); len(msgs) != 1 {
		t.Errorf("asker mailbox = %+v, want one notice", msgs)
	}
}

// sendOnItsWay starts a send whose message beta stores without answering until
// answer is called, and returns once beta has it.
func sendOnItsWay(t *testing.T) (bedA, bedB *listenerBed, send *osExec.Cmd, out *strings.Builder, answer func()) {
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
	bedA.register("asker", deadPID)
	send = bedA.command(bedA.bin, "send", "recado://beta/worker", "on its way")
	send.Env = envWith(bedA.env, map[string]string{"RECADO_ADDR": "asker"})
	out = &strings.Builder{}
	send.Stdout, send.Stderr = out, out
	if err := send.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = send.Process.Kill() })
	select {
	case <-stored:
	case <-time.After(listenerWait):
		t.Fatal("beta did not get the message")
	}
	return bedA, bedB, send, out, answer
}

func startMachineRm(t *testing.T, bed *listenerBed) (done <-chan error, errOut *strings.Builder) {
	t.Helper()
	cmd := bed.command(bed.bin, "machine", "rm", "beta")
	errOut = &strings.Builder{}
	cmd.Stderr = errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	return ended, errOut
}

func TestMachineRmWaitsForAMessageOnItsWayThatIsStored(t *testing.T) {
	bedA, bedB, send, out, answer := sendOnItsWay(t)
	done, errOut := startMachineRm(t, bedA)
	select {
	case err := <-done:
		t.Fatalf("rm ended with the message on its way: %v, %q", err, errOut.String())
	case <-time.After(500 * time.Millisecond):
	}
	answer()
	if err := <-done; err != nil {
		t.Fatalf("rm: %v, %q", err, errOut.String())
	}
	if err := send.Wait(); err != nil || strings.Contains(out.String(), "held") {
		t.Errorf("send = %v, %q; want it stored", err, out.String())
	}
	if strings.Contains(errOut.String(), "dropped") {
		t.Errorf("rm stderr = %q, want nothing dropped", errOut.String())
	}
	if msgs := storedMessages(t, bedA, "asker"); len(msgs) != 0 {
		t.Errorf("asker mailbox = %+v, want no notice", msgs)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 {
		t.Errorf("beta worker mailbox = %+v, want the message", msgs)
	}
}

func TestMachineRmDropsAMessageOnItsWayThatIsNotAnswered(t *testing.T) {
	bedA, _, send, out, _ := sendOnItsWay(t)
	done, errOut := startMachineRm(t, bedA)
	if err := <-done; err != nil {
		t.Fatalf("rm: %v, %q", err, errOut.String())
	}
	if err := send.Wait(); err != nil || !strings.Contains(out.String(), "held for machine") {
		t.Errorf("send = %v, %q; want held", err, out.String())
	}
	msgs := storedMessages(t, bedA, "asker")
	if len(msgs) != 1 || msgs[0].Envelope.Kind != envelope.KindUndeliverable {
		t.Errorf("asker mailbox = %+v, want one undeliverable notice", msgs)
	}
}

func TestMachineRmGivesUpWhileMessagesAreBeingSent(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bed := newListenerBed(t, alpha)
	bed.register("asker", deadPID)
	mustNodeCLI(t, bed, "asker", "send", "recado://beta/worker", "one")
	release, ok, err := bed.st.TryLockHeldSender(beta.id)
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}
	defer release()

	start := time.Now()
	_, errOut, err := runNodeCLIStreams(t, bed, "", "machine", "rm", "beta")
	if took := time.Since(start); took < 5*time.Second {
		t.Errorf("rm gave up after %v, want 5s", took)
	}
	var exit *osExec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("rm = %v, want exit 1", err)
	}
	for _, want := range []string{"was not removed", "messages are being sent to it", "run recado machine rm beta again"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr = %q, want %q", errOut, want)
		}
	}
	if _, err := alpha.reg.LookupPeer("beta"); err != nil {
		t.Errorf("beta after rm gave up: %v", err)
	}
	if held, err := bed.st.HeldForPeer(beta.id); err != nil || len(held) != 1 {
		t.Errorf("held = %+v, %v; want the message kept", held, err)
	}
	if msgs := storedMessages(t, bed, "asker"); len(msgs) != 0 {
		t.Errorf("asker mailbox = %+v, want none", msgs)
	}
}
