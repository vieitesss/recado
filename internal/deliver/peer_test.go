package deliver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func peerRegistry(t *testing.T, names ...string) *machine.Registry {
	t.Helper()
	r := &machine.Registry{
		Path: filepath.Join(t.TempDir(), "recado", "machines.toml"),
		Kinds: map[string]machine.Kind{
			"fake": func(string) []string { return []string{"sh", "-c", "exit 0"} },
		},
	}
	for _, name := range names {
		p, err := machine.ValidatePeer(machine.Peer{
			Name:    name,
			ID:      name + "1111",
			Address: "127.0.0.1:1234",
			Key:     "sha256:" + strings.Repeat("a", 64),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.SetPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func peerEnvelope(t *testing.T, to string, attach bool) envelope.Envelope {
	t.Helper()
	target, err := addr.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("manager"), target, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if attach {
		env.Attachments = []envelope.Attachment{{Name: "report.txt", Path: "/tmp/report.txt", Data: []byte("payload")}}
	}
	return env
}

func assertNothingStored(t *testing.T, f *fixture, envID string) {
	t.Helper()
	if f.st.MailboxHolds("worker", envID) {
		t.Error("the message reached the local Mailbox")
	}
	data, err := os.ReadFile(filepath.Join(f.st.Root(), "outbox.jsonl"))
	if err == nil && strings.TrimSpace(string(data)) != "" {
		t.Errorf("the Outbox holds %q, want none", data)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestPeerRouteSendsDirectlyWithoutEnrolling(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	var gotPeer machine.Peer
	var gotEnv envelope.Envelope
	f.svc.SendPeerContext = func(_ context.Context, p machine.Peer, env envelope.Envelope) PeerResult {
		gotPeer, gotEnv = p, env
		return PeerResult{Outcome: PeerStored}
	}
	env := peerEnvelope(t, "recado://beta/worker", true)
	var enrolled []string
	res, err := f.svc.Send(env, func(machineName, id string) error {
		enrolled = append(enrolled, machineName+"/"+id)
		return nil
	})
	if err != nil {
		t.Fatalf("Send = %v", err)
	}
	if gotPeer.Name != "beta" {
		t.Errorf("sent to peer %+v, want beta", gotPeer)
	}
	if len(gotEnv.Attachments) != 1 || gotEnv.Attachments[0].Name != "report.txt" ||
		gotEnv.Attachments[0].Path != "" || string(gotEnv.Attachments[0].Data) != "payload" {
		t.Errorf("wire attachments = %+v, want bytes without a local path", gotEnv.Attachments)
	}
	if res.Message.Envelope.ID != env.ID || res.Message.Short != strings.ToLower(env.ID) ||
		res.Message.State != store.StateStored || res.Pushed || res.Gone {
		t.Errorf("result = %+v, want stored under the message id without pushed or gone", res)
	}
	if len(enrolled) != 0 {
		t.Errorf("enrolled = %v, want no Relay enrollment for a Peer", enrolled)
	}
	assertNothingStored(t, f, env.ID)
}

func TestPeerRouteRefusedFailsInOneLineAndKeepsNothing(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		return PeerResult{Outcome: PeerRefused, Reason: "unknown agent \"worker\"\nretry later"}
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	res, err := f.svc.Send(env, nil)
	if err == nil {
		t.Fatal("Send succeeded, want refusal")
	}
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("error has more than one line: %q", err)
	}
	for _, want := range []string{`machine "beta"`, `unknown agent "worker"`, "refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if res.Message.Envelope.ID != "" {
		t.Errorf("result has message %s, want none", res.Message.Envelope.ID)
	}
	assertNothingStored(t, f, env.ID)
}

func TestPeerRouteFaultsAreHeldWithTheReason(t *testing.T) {
	for _, tc := range []struct {
		name      string
		result    PeerResult
		wantParts []string
	}{
		{
			name:      "not reached",
			result:    PeerResult{Outcome: PeerNotSent, Err: errors.New("peer unreachable: connection refused")},
			wantParts: []string{"connection refused"},
		},
		{
			name:      "wrong key",
			result:    PeerResult{Outcome: PeerNotSent, Err: errors.New("peer key handshake failed"), KeyFailure: true},
			wantParts: []string{"peer key handshake failed", "recado machine add"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, false)
			f.svc.Machines = peerRegistry(t, "beta")
			f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult { return tc.result }
			env := peerEnvelope(t, "recado://beta/worker", false)
			res, err := f.svc.Send(env, nil)
			if err != nil {
				t.Fatalf("Send = %v, want a held message", err)
			}
			if !res.Held || res.HeldMachine != "beta" {
				t.Errorf("result = %+v, want held for beta", res)
			}
			for _, want := range tc.wantParts {
				if !strings.Contains(res.HeldReason, want) {
					t.Errorf("held reason = %q, want %q", res.HeldReason, want)
				}
			}
			if res.Message.Envelope.ID != env.ID {
				t.Errorf("result has message %s, want %s", res.Message.Envelope.ID, env.ID)
			}
			held, err := f.st.HeldForPeer("beta1111")
			if err != nil {
				t.Fatal(err)
			}
			if len(held) != 1 || held[0].Envelope.ID != env.ID || held[0].LastError == "" || held[0].LastErrorAt.IsZero() {
				t.Fatalf("held queue = %+v, want %s with time and last error", held, env.ID)
			}
			assertNothingStored(t, f, env.ID)
		})
	}
}

func TestPeerRouteUncertainIsHeldWithMessageID(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		return PeerResult{Outcome: PeerUncertain, Err: errors.New("read answer: connection reset")}
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	res, err := f.svc.Send(env, nil)
	if err != nil {
		t.Fatalf("Send = %v, want a held message", err)
	}
	if !res.Held || !strings.Contains(res.HeldReason, "connection reset") {
		t.Errorf("result = %+v, want held with connection reset", res)
	}
	if strings.Contains(res.HeldReason, "cannot tell") {
		t.Errorf("held reason = %q still says the outcome is uncertain", res.HeldReason)
	}
	held, err := f.st.HeldForPeer("beta1111")
	if err != nil || len(held) != 1 || held[0].Envelope.ID != env.ID {
		t.Fatalf("held queue = %+v, %v; want %s", held, err, env.ID)
	}
}

func TestPeerRouteWinsOverMachineEntry(t *testing.T) {
	f := setup(t, false)
	reg := peerRegistry(t, "beta")
	if err := reg.Add("beta", "fake", "target"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "command-ran")
	reg.Kinds["fake"] = func(string) []string { return []string{"sh", "-c", "echo ran >> " + marker + "; exit 1"} }
	f.svc.Machines = reg
	called := false
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		called = true
		return PeerResult{Outcome: PeerStored}
	}
	if _, err := f.svc.Send(peerEnvelope(t, "recado://beta/worker", false), nil); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if !called {
		t.Fatal("Send did not use the Peer route")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command prefix ran for a Peer: %v", err)
	}
}

func TestPeerRouteFaultDoesNotFallBackToMachine(t *testing.T) {
	f := setup(t, false)
	reg := peerRegistry(t, "beta")
	if err := reg.Add("beta", "fake", "target"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "command-ran")
	reg.Kinds["fake"] = func(string) []string { return []string{"sh", "-c", "echo ran >> " + marker} }
	f.svc.Machines = reg
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		return PeerResult{Outcome: PeerNotSent, Err: errors.New("peer unreachable")}
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	res, err := f.svc.Send(env, func(string, string) error { return nil })
	if err != nil || !res.Held {
		t.Fatalf("Send = %+v, %v; want a held message", res, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command prefix ran after a Peer fault: %v", err)
	}
	assertNothingStored(t, f, env.ID)
}

func TestNonPeerMachineKeepsCommandRoute(t *testing.T) {
	f := setup(t, false)
	env := peerEnvelope(t, "recado://rpi/worker", false)
	delivered := filepath.Join(t.TempDir(), "delivered.jsonl")
	f.svc.Machines = commandRegistry(t, commandScript(env.ID, delivered))
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("a machine that is not a Peer used the Peer route")
		return PeerResult{}
	}
	res, err := f.svc.Send(env, func(string, string) error { return nil })
	if err != nil {
		t.Fatalf("Send = %v", err)
	}
	if res.Message.Envelope.ID != env.ID {
		t.Errorf("result message = %q, want %q", res.Message.Envelope.ID, env.ID)
	}
	raw, err := os.ReadFile(delivered)
	if err != nil || !strings.Contains(string(raw), env.ID) {
		t.Errorf("delivered = %q, %v; want envelope %s", raw, err, env.ID)
	}
}

func TestUpstreamAddressOfAPeerUsesThePeerRoute(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	var sentTo string
	f.svc.SendPeerContext = func(_ context.Context, p machine.Peer, _ envelope.Envelope) PeerResult {
		sentTo = p.Name
		return PeerResult{Outcome: PeerStored}
	}
	env := peerEnvelope(t, "recado+upstream://beta1111/worker", false)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if sentTo != "beta" {
		t.Errorf("sent to Peer %q, want beta", sentTo)
	}
	assertNothingStored(t, f, env.ID)
}

// An Upstream address names an installation id, so a Peer's name in one is
// not that Peer.
func TestUpstreamAddressOfNoPeerStaysOnOutbox(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("an address of no Peer used the Peer route")
		return PeerResult{}
	}
	env := peerEnvelope(t, "recado+upstream://beta/worker", true)
	res, err := f.svc.Send(env, nil)
	if err != nil {
		t.Fatalf("Send = %v", err)
	}
	if res.Message.State != store.StateStored || len(res.Message.Envelope.Attachments) != 1 ||
		res.Message.Envelope.Attachments[0].Path != "" || string(res.Message.Envelope.Attachments[0].Data) != "payload" {
		t.Errorf("result = %+v, want the message in the Outbox with attachment bytes", res)
	}
	batch, err := f.st.ReadOutbox(0, []string{"beta"})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 1 {
		t.Errorf("Outbox holds %d records, want 1", len(batch.Records))
	}
}

// A machines.toml that cannot be read may hide a Peer, so the message must not
// take the route of a machine that is not one: for an Upstream address that is
// the Outbox, which the Relay reads.
func TestSendFailsWhenMachinesFileCannotBeRead(t *testing.T) {
	for _, to := range []string{"recado+upstream://beta1111/worker", "recado://beta/worker"} {
		t.Run(to, func(t *testing.T) {
			f := setup(t, false)
			f.svc.Machines = peerRegistry(t, "beta")
			f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
				t.Error("sent to a Peer that could not be looked up")
				return PeerResult{}
			}
			if err := os.WriteFile(f.svc.Machines.Path, []byte("[[[broken"), store.FileMode); err != nil {
				t.Fatal(err)
			}
			env := peerEnvelope(t, to, false)
			res, err := f.svc.Send(env, nil)
			if err == nil || !strings.Contains(err.Error(), f.svc.Machines.Path) {
				t.Errorf("Send = %+v, %v; want an error naming %s", res, err, f.svc.Machines.Path)
			}
			assertNothingStored(t, f, env.ID)
			if held, err := f.st.ListHeld(); err != nil || len(held) != 0 {
				t.Errorf("held = %+v, %v; want none", held, err)
			}
		})
	}
}

func TestPeerRouteWithoutSenderDoesNotFallBack(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	env := peerEnvelope(t, "recado://beta/worker", false)
	_, err := f.svc.Send(env, nil)
	if err == nil {
		t.Fatal("Send succeeded without a Peer sender")
	}
	if want := fmt.Sprintf("machine %q", "beta"); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want %q", err, want)
	}
	held, heldErr := f.st.HeldForPeer("beta1111")
	if heldErr != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want nothing held", held, heldErr)
	}
	assertNothingStored(t, f, env.ID)
}

func waitForHeld(t *testing.T, f *fixture, peerID string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := f.st.HeldForPeer(peerID)
		if err == nil && len(msgs) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("held queue for %s never had %d messages", peerID, want)
}

func TestPeerHeldAfterSaveReportsHeldWhenLockIsUnreadable(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("sent although its queue could not be locked")
		return PeerResult{}
	}
	lockPath := filepath.Join(f.st.Root(), "held", "beta1111", "drain.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	res, err := f.svc.Send(env, nil)
	if err != nil {
		t.Fatalf("Send = %v, want a held result exit 0", err)
	}
	if !res.Held || res.HeldMachine != "beta" || res.HeldReason == "" {
		t.Fatalf("result = %+v, want held with a reason", res)
	}
	msgs, herr := f.st.HeldForPeer("beta1111")
	if herr != nil || len(msgs) != 1 || msgs[0].Envelope.ID != env.ID {
		t.Fatalf("held queue = %+v, %v; want the saved message", msgs, herr)
	}
}

func TestPeerHeldAfterSaveReportsHeldWhenOutcomeIsUnreadable(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.PeerSendWindow = 2 * time.Second
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("sent although another process holds the drain lock")
		return PeerResult{}
	}
	release, ok, err := f.st.TryLockHeldSender("beta1111")
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}
	defer release()
	env := peerEnvelope(t, "recado://beta/worker", false)
	type got struct {
		res Result
		err error
	}
	done := make(chan got, 1)
	go func() {
		res, err := f.svc.Send(env, nil)
		done <- got{res, err}
	}()
	waitForHeld(t, f, "beta1111", 1)
	resultPath := filepath.Join(f.st.Root(), "held", "beta1111", "result", env.ID)
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resultPath, []byte("{not an outcome"), store.FileMode); err != nil {
		t.Fatal(err)
	}
	select {
	case g := <-done:
		if g.err != nil {
			t.Fatalf("Send = %v, want held exit 0", g.err)
		}
		if !g.res.Held || g.res.HeldReason == "" {
			t.Fatalf("result = %+v, want held with a reason", g.res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Send did not return after an unreadable outcome")
	}
}

func TestPeerDrainRefusalNotifiesOnePerProcessAndStopsOnRemoveFailure(t *testing.T) {
	for _, outcome := range []string{"stored", "refused"} {
		t.Run(outcome, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("permission test needs a non-root user")
			}
			f := setup(t, false)
			f.svc.Machines = peerRegistry(t, "beta")
			f.svc.PeerSendWindow = 300 * time.Millisecond
			f.register(t, "other-sender", deadPID, store.AgentIdle)
			f.register(t, "manager", deadPID, store.AgentIdle)
			attempts := 0
			f.svc.SendPeerContext = func(_ context.Context, _ machine.Peer, env envelope.Envelope) PeerResult {
				attempts++
				if outcome == "refused" {
					return PeerResult{Outcome: PeerRefused, Reason: "unknown agent"}
				}
				return PeerResult{Outcome: PeerStored}
			}
			head := peerEnvelope(t, "recado://beta/worker", false)
			head.From = addr.Local("other-sender")
			trigger := peerEnvelope(t, "recado://beta/worker", false)
			now := time.Now()
			if err := f.st.EnqueueHeld("beta1111", head, now); err != nil {
				t.Fatal(err)
			}
			if err := f.st.EnqueueHeld("beta1111", trigger, now); err != nil {
				t.Fatal(err)
			}
			queueDir := filepath.Join(f.st.Root(), "held", "beta1111", "queue")
			if err := os.Chmod(queueDir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(queueDir, 0o700) })
			res, err := f.svc.Send(trigger, nil)
			if err != nil {
				t.Fatalf("Send = %v, want a held result", err)
			}
			if !res.Held || attempts != 1 {
				t.Errorf("result = %+v attempts=%d, want held after one try", res, attempts)
			}
			notices, merr := f.st.Messages("other-sender")
			if merr != nil {
				t.Fatal(merr)
			}
			if outcome == "refused" {
				if len(notices) != 1 || notices[0].Envelope.Kind != envelope.KindUndeliverable {
					t.Errorf("other-sender notices = %+v, want exactly one undeliverable notice", notices)
				}
			} else if len(notices) != 0 {
				t.Errorf("other-sender notices = %+v, want none for a stored message", notices)
			}
		})
	}
}

func TestPeerWaitingSenderReportsDroppedQueueAsError(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.PeerSendWindow = 2 * time.Second
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("sent although another process holds the drain lock")
		return PeerResult{}
	}
	release, ok, err := f.st.TryLockHeldSender("beta1111")
	if err != nil || !ok {
		t.Fatalf("hold drain lock: ok=%v err=%v", ok, err)
	}
	defer release()
	env := peerEnvelope(t, "recado://beta/worker", false)
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Send(env, nil)
		done <- err
	}()
	waitForHeld(t, f, "beta1111", 1)
	if _, err := f.st.DropHeldForPeer("beta1111", func(envelope.Envelope) {}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "dropped") {
			t.Fatalf("Send error = %v, want it reported as dropped", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Send did not return after its queue was dropped")
	}
}

func TestPeerDrainFaultAfterQueueDroppedReportsDropped(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		if _, err := f.st.DropHeldForPeer("beta1111", func(envelope.Envelope) {}); err != nil {
			t.Fatal(err)
		}
		return PeerResult{Outcome: PeerNotSent, Err: errors.New("unreachable")}
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	_, err := f.svc.Send(env, nil)
	if err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Fatalf("Send error = %v, want it reported as dropped", err)
	}
}
