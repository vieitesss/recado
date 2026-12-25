package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

func TestRelayDrainsRewritesAndResumes(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, fake := newTestApp(t, true)
	startSession(t, local, "manager")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "answer")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	mustExec(t, local, "", "relay", "rpi")
	t.Setenv("RECADO_ADDR", "manager")
	var got struct {
		Messages []message `json:"messages"`
	}
	got = decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, local, "", "inbox", "--peek", "--json"))
	if len(got.Messages) != 1 || got.Messages[0].Envelope.From.String() != "recado://rpi/worker" || got.Messages[0].Envelope.To.String() != "recado://local/manager" || got.Messages[0].Envelope.Body != "answer" {
		t.Fatalf("messages = %+v", got.Messages)
	}
	mustExec(t, local, "", "relay", "rpi")
	got = decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, local, "", "inbox", "--peek", "--json"))
	if len(got.Messages) != 1 {
		t.Fatalf("restart delivered %d messages", len(got.Messages))
	}
	if err := os.WriteFile(filepath.Join(local.Root, "relay", "rpi.cursor"), []byte("0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustExec(t, local, "", "relay", "rpi")
	got = decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, local, "", "inbox", "--peek", "--json"))
	if len(got.Messages) != 1 {
		t.Fatalf("replayed delivery stored %d messages", len(got.Messages))
	}
	pushes, err := fake.Pushes()
	if err != nil || len(pushes) != 1 {
		t.Fatalf("replayed delivery pushed %d times: %v", len(pushes), err)
	}
}

func TestRelayRepairsTornSenderAndKeepsLiveSender(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	t.Setenv("RECADO_ADDR", "manager")
	local.Machines = remoteTestRegistry(t)
	localStore, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := localStore.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	senders := filepath.Join(local.Root, "relay", "rpi.senders")
	if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(senders, []byte("man"), 0600); err != nil {
		t.Fatal(err)
	}
	mustExec(t, local, "", "send", "rpi/worker", "question")
	data, err := os.ReadFile(senders)
	if err != nil || string(data) != "manager\n" {
		t.Fatalf("senders after send = %q, %v; want manager\\n", data, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var relayErr error
	go func() {
		cmd := newRootCmd(local)
		cmd.SetArgs([]string{"relay", "rpi"})
		relayErr = cmd.ExecuteContext(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("relay did not stop after cancellation")
		}
	}()
	select {
	case <-done:
		t.Fatalf("relay exited while sender live: %v", relayErr)
	case <-time.After(600 * time.Millisecond):
	}

	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "answer")
	deadline := time.Now().Add(4 * time.Second)
	for {
		messages, err := localStore.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) == 1 && messages[0].Envelope.Body == "answer" {
			break
		}
		select {
		case <-done:
			t.Fatalf("relay exited while sender live: %v", relayErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("relay did not deliver answer while sender remained live")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRelayIgnoresUnterminatedSender(t *testing.T) {
	remote, _ := newTestApp(t, false)
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	for _, tail := range []string{"manager", "bad/id"} {
		t.Run(tail, func(t *testing.T) {
			local, _ := newTestApp(t, false)
			local.Machines = remoteTestRegistry(t)
			st, err := local.store()
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
				t.Fatal(err)
			}
			senders := filepath.Join(local.Root, "relay", "rpi.senders")
			if err := os.MkdirAll(filepath.Dir(senders), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(senders, []byte("unknown\n"+tail), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				cmd := newRootCmd(local)
				cmd.SetArgs([]string{"relay", "rpi"})
				done <- cmd.ExecuteContext(ctx)
			}()
			select {
			case err := <-done:
				cancel()
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				cancel()
				<-done
				t.Fatal("relay did not exit when only an unterminated sender remained")
			}
		})
	}
}

func TestRelaySingleInstanceAndIdleExit(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "manager")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	// The record the Relay writes once it holds its instance lock. Probing the
	// lock itself could make the Relay find it taken.
	record := strconv.Itoa(os.Getpid()) + " "
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.lock"))
		if err == nil && strings.HasPrefix(string(data), record) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first relay did not acquire lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, err = exec(t, local, "", "relay", "rpi")
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second relay: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("relay exited while sender live: %v", err)
	default:
	}
	if err := st.Register(store.Agent{ID: "manager", PID: 0}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit after sender disappeared")
	}
}

func TestRelayCountsADamagedSenderAsNotLive(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "broken-77")
	writeAgent(t, local, "broken-77", "{")
	// Its only Sender is not live, so the Relay has nothing to do and exits.
	mustExec(t, local, "", "relay", "rpi")
}

func TestRelayServesALiveSenderBesideADamagedOne(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "answer")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	// The damaged Sender comes first: every liveness check reads it.
	enrollRelay(t, st, "rpi", "broken-77")
	enrollRelay(t, st, "rpi", "manager")
	writeAgent(t, local, "broken-77", "{")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		messages, err := st.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(messages) == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("relay stopped: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("relay delivered nothing")
		}
	}
	// Long enough for several heartbeats: none of them may write anything.
	select {
	case err := <-done:
		t.Fatalf("relay stopped: %v", err)
	case <-time.After(time.Second):
	}
	if log, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log")); err != nil || len(log) != 0 {
		t.Errorf("relay log = %q, %v; want empty", log, err)
	}
	if err := st.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit with no live sender")
	}
}

func TestRelayAdvancesPastUndeliverableAfterGrace(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	t.Setenv("RECADO_ADDR", "worker")
	first := decode[sent](t, mustExec(t, remote, "", "send", "recado+upstream://"+host+"/ghost", "stuck", "--json"))
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "delivered")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	logPath := filepath.Join(local.Root, "relay", "rpi.log")
	deadline := time.Now().Add(4 * time.Second)
	var logged []byte
	for {
		logged, _ = os.ReadFile(logPath)
		if strings.Contains(string(logged), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", logged)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if msgs, err := st.Messages("manager"); err != nil || len(msgs) != 0 {
		t.Fatalf("before grace messages = %+v, %v; want none", msgs, err)
	}
	clock.Advance(2*time.Minute + time.Second)
	deadline = time.Now().Add(4 * time.Second)
	for {
		msgs, err := st.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 1 {
			if msgs[0].Envelope.Body != "delivered" {
				t.Fatalf("message = %+v", msgs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("message behind undeliverable was not delivered after grace period")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(string(logged), first.ID) || !strings.Contains(string(logged), "ghost") || !strings.Contains(string(logged), "(age ") {
		t.Fatalf("waiting log lacks message id, recipient and age: %s", logged)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestRelayRetriesUndeliverableMessageWithoutAdvancing(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	upstream, err := addr.Parse("recado+upstream://" + hostname(t) + "/manager")
	if err != nil {
		t.Fatal(err)
	}
	invalid, err := envelope.New(addr.Address{Machine: "other", Agent: "worker"}, upstream, envelope.KindMessage, "retry me", nil)
	if err != nil {
		t.Fatal(err)
	}
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.AppendOutbox(invalid); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "invalid remote sender") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.cursor")); err == nil && strings.TrimSpace(string(b)) != "0" {
		t.Fatalf("cursor advanced on failure: %s", b)
	}
	valid, err := envelope.New(addr.Local("worker"), upstream, envelope.KindMessage, "retry me", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := valid.Line()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remote.Root, "outbox.jsonl"), line, 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	for {
		msgs, err := st.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 1 {
			if msgs[0].Envelope.Body != "retry me" || msgs[0].Envelope.ID != valid.ID {
				t.Fatalf("message = %+v", msgs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("message was not retried")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := st.Register(store.Agent{ID: "observer"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit")
	}
}

func TestRelayPersistsUndeliverableFirstFailureAcrossRestart(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/ghost", "stuck")
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "after restart")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	start := func(a *app) (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		cmd := newRootCmd(a)
		cmd.SetArgs([]string{"relay", "rpi"})
		done := make(chan error, 1)
		go func() { done <- cmd.ExecuteContext(ctx) }()
		return cancel, done
	}
	cancel1, done1 := start(local)
	defer cancel1()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel1()
	select {
	case err := <-done1:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
	clock.Advance(2*time.Minute + time.Second)
	restarted := &app{Root: local.Root, Harnesses: local.Harnesses, Machines: local.Machines, startRelay: local.startRelay, now: clock.Now}
	cancel2, done2 := start(restarted)
	defer cancel2()
	deadline = time.Now().Add(4 * time.Second)
	for {
		msgs, err := st.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 1 {
			if msgs[0].Envelope.Body != "after restart" {
				t.Fatalf("message = %+v", msgs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first failure time did not survive relay restart")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel2()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restarted relay did not stop")
	}
}

func TestRelayClearsFirstFailureAfterRecipientRegisters(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	t.Setenv("RECADO_ADDR", "worker")
	first := decode[sent](t, mustExec(t, remote, "", "send", "recado+upstream://"+host+"/ghost", "resumed", "--json"))
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	start := func(a *app) (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		cmd := newRootCmd(a)
		cmd.SetArgs([]string{"relay", "rpi"})
		done := make(chan error, 1)
		go func() { done <- cmd.ExecuteContext(ctx) }()
		return cancel, done
	}
	cancel1, done1 := start(local)
	defer cancel1()
	logPath := filepath.Join(local.Root, "relay", "rpi.log")
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(logPath)
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	statePath := filepath.Join(local.Root, "relay", "rpi.undeliverable-state")
	state, err := os.ReadFile(statePath)
	if err != nil || !strings.Contains(string(state), first.ID) {
		t.Fatalf("first failure state = %q, %v; want message %s", state, err, first.ID)
	}
	cancel1()
	select {
	case err := <-done1:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
	if err := st.Register(store.Agent{ID: "ghost"}); err != nil {
		t.Fatal(err)
	}
	restarted := &app{Root: local.Root, Harnesses: local.Harnesses, Machines: local.Machines, startRelay: local.startRelay, now: clock.Now}
	cancel2, done2 := start(restarted)
	defer cancel2()
	deadline = time.Now().Add(4 * time.Second)
	for {
		msgs, err := st.Messages("ghost")
		if err != nil {
			t.Fatal(err)
		}
		state, _ := os.ReadFile(statePath)
		if len(msgs) == 1 && !strings.Contains(string(state), first.ID) {
			if msgs[0].Envelope.Body != "resumed" {
				t.Fatalf("message = %+v", msgs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivered %d messages; state = %s; want delivery and first-failure entry cleared", len(msgs), state)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel2()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restarted relay did not stop")
	}
}

func TestRelaySendsUndeliverableNoticeToOriginalSender(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_ADDR", "worker")
	first := decode[sent](t, mustExec(t, remote, "", "send", "recado+upstream://"+host+"/ghost", "stuck", "--json"))
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	clock.Advance(2*time.Minute + time.Second)
	deadline = time.Now().Add(4 * time.Second)
	upstream := "recado+upstream://" + host + "/ghost"
	id, err := local.Machines.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	for {
		msgs, err := remoteStore.Messages("worker")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 1 {
			notice := msgs[0].Envelope
			if notice.Kind != envelope.KindUndeliverable {
				t.Fatalf("notice kind = %q, want %q", notice.Kind, envelope.KindUndeliverable)
			}
			if want := "recado+upstream://" + id + "/ghost"; notice.To.String() != "recado://local/worker" || notice.From.String() != want {
				t.Fatalf("notice from %s to %s, want %s to recado://local/worker", notice.From, notice.To, want)
			}
			if !strings.Contains(notice.Body, first.ID) || !strings.Contains(notice.Body, upstream) {
				t.Fatalf("notice body = %q, want message id %s and recipient %s", notice.Body, first.ID, upstream)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("notice was not delivered to the original sender")
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.undeliverable"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("undeliverable file has %d lines: %s", len(lines), data)
	}
	var rec struct {
		Envelope envelope.Envelope `json:"envelope"`
		Reason   string            `json:"reason"`
		Time     string            `json:"time"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Envelope.ID != first.ID || rec.Envelope.To.String() != upstream || !strings.Contains(rec.Reason, "unknown agent") {
		t.Fatalf("record = %+v", rec)
	}
	if _, err := envelope.ParseTime(rec.Time); err != nil {
		t.Fatalf("record time %q: %v", rec.Time, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestRelayNoticeFailureDoesNotBlockCursor(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	t.Setenv("RECADO_ADDR", "ghost-sender")
	first := decode[sent](t, mustExec(t, remote, "", "send", "recado+upstream://"+host+"/missing", "stuck", "--json"))
	mustExec(t, remote, "", "send", "recado+upstream://"+host+"/manager", "after notice failure")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	clock.Advance(2*time.Minute + time.Second)
	deadline = time.Now().Add(4 * time.Second)
	for {
		msgs, err := st.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 1 {
			if msgs[0].Envelope.Body != "after notice failure" {
				t.Fatalf("message = %+v", msgs[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failed notice blocked the cursor")
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.undeliverable"))
	if err != nil || !strings.Contains(string(data), first.ID) {
		t.Fatalf("undeliverable record = %q, %v; want message %s", data, err, first.ID)
	}
	cursor, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.cursor"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(cursor)), 10, 64)
	if err != nil || n <= 0 {
		t.Fatalf("cursor = %q, %v; want advanced", cursor, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestRelayFilesUndeliverableKindWithoutNotice(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	host := hostname(t)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_ADDR", "worker")
	first := decode[sent](t, mustExec(t, remote, "", "send", "recado+upstream://"+host+"/ghost", "already a notice", "--kind", envelope.KindUndeliverable, "--json"))
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	clock := newTestClock(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	local.now = clock.Now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	clock.Advance(2*time.Minute + time.Second)
	deadline = time.Now().Add(4 * time.Second)
	for {
		cursor, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.cursor"))
		if strings.TrimSpace(string(cursor)) != "" && strings.TrimSpace(string(cursor)) != "0" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay did not advance past an undeliverable-kind message")
		}
		time.Sleep(20 * time.Millisecond)
	}
	msgs, err := remoteStore.Messages("worker")
	if err != nil || len(msgs) != 0 {
		t.Fatalf("undeliverable-kind message sent a notice: %+v, %v", msgs, err)
	}
	data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.undeliverable"))
	if err != nil || !strings.Contains(string(data), first.ID) {
		t.Fatalf("undeliverable record = %q, %v; want message %s", data, err, first.ID)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestRelayExitsWhenLastSenderDiesWithUndeliverableBacklog(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/gone", "stuck")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "observer", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	enrollRelay(t, st, "rpi", "observer")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := newRootCmd(local)
	cmd.SetArgs([]string{"relay", "rpi"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.log"))
		if strings.Contains(string(data), "unknown agent") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no delivery failure logged: %s", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := st.Register(store.Agent{ID: "observer"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay did not exit after its last sender died with a stuck backlog")
	}
}

type testClock struct{ nanos atomic.Int64 }

func newTestClock(start time.Time) *testClock {
	c := &testClock{}
	c.nanos.Store(start.UnixNano())
	return c
}

func (c *testClock) Now() time.Time { return time.Unix(0, c.nanos.Load()).UTC() }

func (c *testClock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

func enrollRelay(t *testing.T, st *store.Store, machine, id string) {
	t.Helper()
	r := relay.Relay{Delivery: &deliver.Service{Store: st}, Start: func(string) error { return nil }}
	if err := r.Enroll(machine, id); err != nil {
		t.Fatal(err)
	}
}

func hostname(t *testing.T) string {
	t.Helper()
	s, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRelayCountsASenderWhoseEntryIsNotAFileAsNotLive(t *testing.T) {
	for _, tc := range notAFile {
		t.Run(tc.name, func(t *testing.T) {
			remote, _ := newTestApp(t, false)
			local, _ := newTestApp(t, false)
			t.Setenv("RECADO_TEST_REMOTE", "1")
			t.Setenv("RECADO_STATE_DIR", remote.Root)
			local.Machines = remoteTestRegistry(t)
			st, err := local.store()
			if err != nil {
				t.Fatal(err)
			}
			enrollRelay(t, st, "rpi", "broken-77")
			agents := filepath.Join(local.Root, "agents")
			if err := os.MkdirAll(agents, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.create(filepath.Join(agents, "broken-77.json")); err != nil {
				t.Fatal(err)
			}
			// Its only Sender is not live, so the Relay has nothing to do and exits.
			mustExec(t, local, "", "relay", "rpi")
		})
	}
}

func TestRelayRecoversFromAStaleCursorAndLogsOneLine(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "answer")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	st, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(local.Root, "relay", "rpi")
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".cursor", []byte("1000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := (relay.Relay{Delivery: &deliver.Service{Store: st, Machines: local.Machines}}).Run(ctx, "rpi"); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(base + ".log")
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatalf("relay never caught up; log: %.500s", log)
	}
	messages, err := st.Messages("manager")
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %+v, %v", messages, err)
	}
	if lines := strings.Count(string(log), "\n"); lines != 1 || !strings.Contains(string(log), "reading it again from the start") {
		t.Fatalf("log = %q, want one line for the reset", log)
	}
}

func TestRelayTreatsAnUnusableCursorAsZeroAndDoesNotRepeatDeliveries(t *testing.T) {
	remote, _ := newTestApp(t, false)
	local, fake := newTestApp(t, true)
	startSession(t, local, "manager")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, remote, "", "send", "recado+upstream://"+hostname(t)+"/manager", "answer")
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local.Machines = remoteTestRegistry(t)
	mustExec(t, local, "", "relay", "rpi")

	base := filepath.Join(local.Root, "relay", "rpi")
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".cursor", []byte("not a cursor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustExec(t, local, "", "relay", "rpi")

	t.Setenv("RECADO_ADDR", "manager")
	got := decode[struct {
		Messages []message `json:"messages"`
	}](t, mustExec(t, local, "", "inbox", "--peek", "--json"))
	if len(got.Messages) != 1 {
		t.Fatalf("messages = %d, want the delivered one once", len(got.Messages))
	}
	pushes, err := fake.Pushes()
	if err != nil || len(pushes) != 1 {
		t.Fatalf("replay pushed %d times: %v", len(pushes), err)
	}
	log, err := os.ReadFile(base + ".log")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "relay cursor") || !strings.Contains(string(log), "invalid relay cursor") || !strings.Contains(string(log), "treating as 0") {
		t.Fatalf("log = %q, want the unusable cursor logged as treated as 0", log)
	}
}
