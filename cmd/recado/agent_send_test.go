package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

func TestAgentSendAndReplyLocallyDoNotEnroll(t *testing.T) {
	a, _ := newTestApp(t, false)
	svc, err := a.service()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"manager", "worker"} {
		if err := svc.Store.Register(store.Agent{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	r := relay.Relay{Delivery: svc, Start: func(machine string) error {
		t.Fatalf("started relay for local route: %s", machine)
		return nil
	}}
	question, err := envelope.New(addr.Local("manager"), addr.Local("worker"), envelope.KindQuestion, "question", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Send(question); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reply(addr.Local("worker"), question.ID, "answer"); err != nil {
		t.Fatal(err)
	}
	messages, err := svc.Store.Messages("manager")
	if err != nil || len(messages) != 1 || messages[0].Envelope.ReplyTo != question.ID {
		t.Fatalf("local answer = %+v, %v", messages, err)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "relay")); !os.IsNotExist(err) {
		t.Fatalf("local send created relay state: %v", err)
	}
}

func TestAgentSendAndReplyUpstreamDoNotEnroll(t *testing.T) {
	a, _ := newTestApp(t, false)
	svc, err := a.service()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	upstream := addr.Address{Machine: "host", Agent: "manager", Upstream: true}
	question, err := envelope.New(upstream, addr.Local("worker"), envelope.KindQuestion, "question", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deliver(question); err != nil {
		t.Fatal(err)
	}
	r := relay.Relay{Delivery: svc, Start: func(machine string) error {
		t.Fatalf("started relay for upstream route: %s", machine)
		return nil
	}}
	message, err := envelope.New(addr.Local("worker"), upstream, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Send(message); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reply(addr.Local("worker"), question.ID, "answer"); err != nil {
		t.Fatal(err)
	}
	out := mustExec(t, a, "", "outbox", "--host", "host", "--json")
	decoder := json.NewDecoder(strings.NewReader(out))
	var first, second struct {
		Envelope envelope.Envelope `json:"envelope"`
	}
	if err := decoder.Decode(&first); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(&second); err != nil {
		t.Fatal(err)
	}
	if first.Envelope.ID != message.ID || second.Envelope.Body != "answer" || second.Envelope.ReplyTo != question.ID {
		t.Fatalf("upstream records = %+v, %+v", first, second)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "relay")); !os.IsNotExist(err) {
		t.Fatalf("upstream send created relay state: %v", err)
	}
}

// sendWithoutRelay prepares a remote send that is delivered but then cannot
// start its Relay, so it has a warning to write.
func sendWithoutRelay(t *testing.T) (local *app, remoteStore *store.Store) {
	t.Helper()
	remote, _ := newTestApp(t, false)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	t.Setenv("RECADO_ADDR", "manager")
	local, _ = newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)
	local.startRelay = func(string) error { return errors.New("relay startup failed") }
	return local, remoteStore
}

// The worker has no live session, so the send also has a note that it is gone.
func TestDeliveredSendSucceedsWhenStderrCannotBeWritten(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(string) error
	}{
		{"warning and note", nil},
		{"note only", testRelayStarter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, remoteStore := sendWithoutRelay(t)
			if tc.start != nil {
				local.startRelay = tc.start
			}
			root := newRootCmd(local)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(brokenWriter{syscall.ENOSPC})
			root.SetArgs([]string{"send", "rpi/worker", "hello"})
			if err := root.Execute(); err != nil {
				t.Fatalf("send after delivery: %v", err)
			}
			messages, err := remoteStore.Messages("worker")
			if err != nil || len(messages) != 1 {
				t.Fatalf("remote messages = %+v, %v", messages, err)
			}
			if got, want := out.String(), messages[0].Short+"\n"; got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
		})
	}
}

// A write to a broken pipe on stderr raises SIGPIPE, which only a real process
// shows, so the test binary runs the send as a child of itself.
func TestDeliveredSendSurvivesABrokenStderrPipe(t *testing.T) {
	if os.Getenv("RECADO_TEST_BROKEN_PIPE") == "1" {
		local, _ := newTestApp(t, false)
		local.Machines = remoteTestRegistry(t)
		local.startRelay = func(string) error { return errors.New("relay startup failed") }
		root := newRootCmd(local)
		root.SetArgs([]string{"send", "rpi/worker", "hello"})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		return
	}
	_, remoteStore := sendWithoutRelay(t)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer write.Close()
	if err := read.Close(); err != nil {
		t.Fatal(err)
	}
	child := osexec.Command(os.Args[0], "-test.run=^TestDeliveredSendSurvivesABrokenStderrPipe$")
	child.Env = append(os.Environ(), "RECADO_TEST_BROKEN_PIPE=1")
	child.Stderr = write
	out, err := child.Output()
	if err != nil {
		t.Fatalf("send after delivery: %v, stdout = %q", err, out)
	}
	messages, err := remoteStore.Messages("worker")
	if err != nil || len(messages) != 1 {
		t.Fatalf("remote messages = %+v, %v", messages, err)
	}
	if want := messages[0].Short + "\n"; !strings.HasPrefix(string(out), want) {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

func TestRemoteSendWarnsWhenRepliesMayNotArrive(t *testing.T) {
	for _, command := range []string{"send", "ask", "reply"} {
		for _, step := range []string{"enroll", "start"} {
			for _, format := range []string{"text", "json"} {
				t.Run(command+"/"+step+"/"+format, func(t *testing.T) {
					remote, _ := newTestApp(t, false)
					remoteStore, err := remote.store()
					if err != nil {
						t.Fatal(err)
					}
					if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
						t.Fatal(err)
					}
					t.Setenv("RECADO_TEST_REMOTE", "1")
					t.Setenv("RECADO_STATE_DIR", remote.Root)
					t.Setenv("RECADO_ADDR", "manager")
					local, _ := newTestApp(t, false)
					local.Machines = remoteTestRegistry(t)
					args := []string{command, "rpi/worker", "hello"}
					if command == "reply" {
						svc, err := local.service()
						if err != nil {
							t.Fatal(err)
						}
						if err := svc.Store.Register(store.Agent{ID: "manager"}); err != nil {
							t.Fatal(err)
						}
						question, err := envelope.New(addr.Address{Machine: "rpi", Agent: "worker"}, addr.Local("manager"), envelope.KindQuestion, "question", nil)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := svc.Deliver(question); err != nil {
							t.Fatal(err)
						}
						args[1] = question.ID
					}
					if format == "json" {
						args = append(args, "--json")
					}
					relayDir := filepath.Join(local.Root, "relay")
					var cause string
					if step == "enroll" {
						// A file where the relay directory belongs stops enrollment.
						if err := os.MkdirAll(local.Root, 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(relayDir, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						cause = relayDir
					} else {
						cause = "relay startup failed"
						local.startRelay = func(string) error { return errors.New(cause) }
					}

					failed, warning, err := execStreams(t, local, "", args...)
					if err != nil {
						t.Fatalf("%s after delivery: %v", command, err)
					}
					for _, want := range []string{"warning: message delivered", "replies from rpi may not arrive by themselves", cause} {
						if !strings.Contains(warning, want) {
							t.Errorf("stderr = %q, want %q", warning, want)
						}
					}

					if step == "enroll" {
						if err := os.Remove(relayDir); err != nil {
							t.Fatal(err)
						}
					}
					var started []string
					local.startRelay = func(machine string) error {
						started = append(started, machine)
						return nil
					}
					succeeded, quiet, err := execStreams(t, local, "", args...)
					if err != nil || strings.Contains(quiet, "warning") {
						t.Fatalf("full success: stderr = %q, error = %v", quiet, err)
					}
					messages, err := remoteStore.Messages("worker")
					if err != nil || len(messages) != 2 {
						t.Fatalf("remote messages = %+v, %v; want both delivered", messages, err)
					}
					anonymous := func(out string, m store.Message) string {
						return strings.NewReplacer(m.Envelope.ID, "ID", m.Short, "SHORT").Replace(out)
					}
					if got, want := anonymous(failed, messages[0]), anonymous(succeeded, messages[1]); got != want || got == "" {
						t.Errorf("stdout = %q, want what a full success prints: %q", got, want)
					}
					data, err := os.ReadFile(filepath.Join(relayDir, "rpi.senders"))
					if err != nil || string(data) != "manager\n" || !reflect.DeepEqual(started, []string{"rpi"}) {
						t.Fatalf("after success: senders = %q, started = %v, error = %v", data, started, err)
					}
				})
			}
		}
	}
}

func TestAgentSendDoesNotEnrollAfterRemoteDeliveryFailure(t *testing.T) {
	a, _ := newTestApp(t, false)
	svc, err := a.service()
	if err != nil {
		t.Fatal(err)
	}
	r := relay.Relay{Delivery: svc, Start: func(machine string) error {
		t.Fatalf("started relay after delivery failure: %s", machine)
		return nil
	}}
	env, err := envelope.New(addr.Local("manager"), addr.Address{Machine: "missing", Agent: "worker"}, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Send(env); err == nil {
		t.Fatal("send to missing machine succeeded")
	}
	if _, err := os.Stat(filepath.Join(a.Root, "relay")); !os.IsNotExist(err) {
		t.Fatalf("failed delivery created relay state: %v", err)
	}
}

func TestGenericDeliverDoesNotEnrollRemoteSender(t *testing.T) {
	remote, _ := newTestApp(t, false)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local, _ := newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)
	local.startRelay = func(machine string) error {
		t.Fatalf("generic deliver started relay for %s", machine)
		return nil
	}
	env, err := envelope.New(addr.Local("manager"), addr.Address{Machine: "rpi", Agent: "worker"}, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := env.Line()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, local, string(line), "deliver", "--json")
	messages, err := remoteStore.Messages("worker")
	if err != nil || len(messages) != 1 || messages[0].Envelope.ID != env.ID {
		t.Fatalf("remote messages = %+v, %v; want delivered envelope", messages, err)
	}
	if _, err := os.Stat(filepath.Join(local.Root, "relay")); !os.IsNotExist(err) {
		t.Fatalf("generic deliver created relay state: %v", err)
	}
}

func TestAgentReplyEnrollsRemoteSender(t *testing.T) {
	remote, _ := newTestApp(t, false)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local, _ := newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)
	svc, err := local.service()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	question, err := envelope.New(addr.Address{Machine: "rpi", Agent: "manager"}, addr.Local("worker"), envelope.KindQuestion, "question", map[string]string{"item": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Deliver(question); err != nil {
		t.Fatal(err)
	}
	var started []string
	r := relay.Relay{Delivery: svc, Start: func(machine string) error {
		started = append(started, machine)
		return nil
	}}
	result, err := r.Reply(addr.Local("worker"), question.ID, "answer")
	if err != nil {
		t.Fatal(err)
	}
	messages, err := remoteStore.Messages("manager")
	if err != nil || len(messages) != 1 {
		t.Fatalf("remote messages = %+v, %v; want one answer", messages, err)
	}
	answer := messages[0].Envelope
	if answer.ID != result.Message.Envelope.ID || answer.Body != "answer" || answer.ReplyTo != question.ID || answer.Meta["item"] != "x" {
		t.Fatalf("answer = %+v", answer)
	}
	data, err := os.ReadFile(filepath.Join(local.Root, "relay", "rpi.senders"))
	if err != nil || string(data) != "worker\n" || !reflect.DeepEqual(started, []string{"rpi"}) {
		t.Fatalf("senders = %q, started = %v, error = %v", data, started, err)
	}
}

func TestAgentSendEnrollsRemoteSendersOncePerRunningRelay(t *testing.T) {
	remote, _ := newTestApp(t, false)
	remoteStore, err := remote.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteStore.Register(store.Agent{ID: "worker"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_REMOTE", "1")
	t.Setenv("RECADO_STATE_DIR", remote.Root)
	local, _ := newTestApp(t, false)
	local.Machines = remoteTestRegistry(t)
	if err := local.Machines.Add("other", "fake", "other"); err != nil {
		t.Fatal(err)
	}
	svc, err := local.service()
	if err != nil {
		t.Fatal(err)
	}
	var started []string
	var locks []*os.File
	t.Cleanup(func() {
		for _, lock := range locks {
			store.Unlock(lock)
		}
	})
	r := relay.Relay{Delivery: svc, Start: func(machine string) error {
		started = append(started, machine)
		lock, err := store.LockFile(filepath.Join(local.Root, "relay", machine+".lock"), os.O_RDWR, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			locks = append(locks, lock)
		}
		return err
	}}
	for _, tc := range []struct{ from, machine string }{
		{"manager", "rpi"}, {"manager", "rpi"}, {"other-agent", "rpi"}, {"manager", "other"},
	} {
		env, err := envelope.New(addr.Local(tc.from), addr.Address{Machine: tc.machine, Agent: "worker"}, envelope.KindMessage, "hello", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Send(env); err != nil {
			t.Fatalf("send from %s to %s: %v", tc.from, tc.machine, err)
		}
	}
	if !reflect.DeepEqual(started, []string{"rpi", "other"}) {
		t.Fatalf("started relays = %v", started)
	}
	for machine, want := range map[string]string{"rpi": "manager\nother-agent\n", "other": "manager\n"} {
		data, err := os.ReadFile(filepath.Join(local.Root, "relay", machine+".senders"))
		if err != nil || string(data) != want {
			t.Errorf("%s senders = %q, %v; want %q", machine, data, err, want)
		}
	}
	messages, err := remoteStore.Messages("worker")
	if err != nil || len(messages) != 4 {
		t.Fatalf("remote messages = %+v, %v; want four deliveries", messages, err)
	}
}
