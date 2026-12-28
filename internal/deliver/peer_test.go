package deliver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	f.svc.SendPeer = func(p machine.Peer, env envelope.Envelope) PeerResult {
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
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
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
			f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult { return tc.result }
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
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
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
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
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
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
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
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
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

func TestUpstreamAddressToPeerStaysOnOutbox(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeer = func(machine.Peer, envelope.Envelope) PeerResult {
		t.Fatal("an Upstream address used the Peer route")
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
