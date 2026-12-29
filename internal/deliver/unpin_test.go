package deliver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

func outboxTo(t *testing.T, f *fixture) []string {
	t.Helper()
	batch, err := f.st.ReadOutbox(0, []string{"beta1111"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range batch.Records {
		out = append(out, r.Envelope.ID+" "+r.Envelope.To.String())
	}
	return out
}

func TestAnUnpinnedNameGoesToTheOutbox(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	if err := f.svc.Machines.Unpin("beta"); err != nil {
		t.Fatal(err)
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	if _, err := f.svc.Send(env, nil); err != nil {
		t.Fatal(err)
	}
	want := env.ID + " recado+upstream://beta1111/worker"
	if got := outboxTo(t, f); len(got) != 1 || got[0] != want {
		t.Fatalf("outbox = %q, want %q", got, want)
	}
}

func TestASendOvertakenByUnpinTakesTheOldRoute(t *testing.T) {
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
		t.Error("sent to a machine that is no longer a Peer")
		return PeerResult{Outcome: PeerStored}
	}
	// It runs after the route is chosen and before the message is saved.
	f.svc.CheckPeer = func(machine.Peer, envelope.Envelope) error {
		return f.svc.Machines.Unpin("beta")
	}
	env := peerEnvelope(t, "recado://beta/worker", false)
	res, err := f.svc.Send(env, nil)
	if err != nil || res.Held {
		t.Fatalf("Send = %+v, %v", res, err)
	}
	if got := outboxTo(t, f); len(got) != 1 {
		t.Fatalf("outbox = %q, want the message", got)
	}
	held, err := f.st.HeldForPeer("beta1111")
	if err != nil || len(held) != 0 {
		t.Fatalf("held = %+v, %v; want none", held, err)
	}
}

func TestAPeerOrMachineWinsOverAnUpstreamInTheRoute(t *testing.T) {
	for what, tc := range map[string]struct {
		table string
		want  OutboundRoute
	}{
		"peer":    {"[peers.beta]\nid = \"id-new\"\naddress = \"127.0.0.1:1\"\nkey = \"sha256:" + strings.Repeat("a", 64) + "\"\n", RoutePeer},
		"machine": {"[machines.beta]\nkind = \"fake\"\ntarget = \"beta\"\n", RouteCommand},
	} {
		t.Run(what, func(t *testing.T) {
			f := setup(t, false)
			f.svc.Machines = peerRegistry(t)
			path := f.svc.Machines.Path
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("[upstreams.beta]\nid = \"beta1111\"\n\n"+tc.table), 0o600); err != nil {
				t.Fatal(err)
			}
			env := peerEnvelope(t, "recado://beta/worker", false)
			route, _, sent, err := f.svc.routeOf(env)
			if err != nil || route != tc.want || sent.To != env.To {
				t.Fatalf("routeOf = %q to %s, %v; want %q to %s", route, sent.To, err, tc.want, env.To)
			}
		})
	}
}
