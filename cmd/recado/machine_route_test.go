package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

type routedMachine struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	Route        string `json:"route"`
	LastSent     string `json:"last_sent"`
	LastReceived string `json:"last_received"`
}

func listedRoute(t *testing.T, bed *listenerBed, name string) routedMachine {
	t.Helper()
	out, errOut := mustNodeCLI(t, bed, "", "machine", "ls", "--json")
	if errOut != "" {
		t.Errorf("machine ls stderr = %q", errOut)
	}
	list := decode[struct {
		Machines []routedMachine `json:"machines"`
	}](t, out)
	for _, m := range list.Machines {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("machine ls = %s; want %q in it", out, name)
	return routedMachine{}
}

// recent fails unless value is an RFC 3339 time between since and now.
func recent(t *testing.T, what, value string, since time.Time) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Errorf("%s = %q, want an RFC 3339 time: %v", what, value, err)
		return
	}
	if at.Before(since.Truncate(time.Second)) || at.After(time.Now()) {
		t.Errorf("%s = %q, want a time since %s", what, value, since.Format(time.RFC3339))
	}
}

// routePair is two Peers with a listening agent on each.
func routePair(t *testing.T) (bedA, bedB *listenerBed) {
	t.Helper()
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA = newListenerBed(t, alpha)
	bedB = newListenerBed(t, beta)
	bedA.register("asker", os.Getpid())
	bedB.register("worker", os.Getpid())
	return bedA, bedB
}

func TestMachineLsShowsWhenAPeerWasLastReachedEachWay(t *testing.T) {
	bedA, bedB := routePair(t)
	startPeerListener(t, bedA)
	startPeerListener(t, bedB)

	if m := listedRoute(t, bedA, "beta"); m.Route != "direct" || m.LastSent != "" || m.LastReceived != "" {
		t.Errorf("before any message: %+v, want route direct and no times", m)
	}
	out, _ := mustNodeCLI(t, bedA, "", "machine", "ls")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if got, want := strings.Join(strings.Fields(lines[0]), " "), "NAME KIND TARGET ROUTE LAST SENT LAST RECEIVED"; got != want {
		t.Errorf("header = %q, want %q", got, want)
	}
	if f := strings.Fields(lines[1]); len(f) != 6 || f[3] != "direct" || f[4] != "-" || f[5] != "-" {
		t.Errorf("row before any message = %q, want direct - -", lines[1])
	}

	start := time.Now()
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "there")
	if m := listedRoute(t, bedA, "beta"); m.LastReceived != "" {
		t.Errorf("after only sending: %+v, want no last_received", m)
	} else {
		recent(t, "alpha last_sent", m.LastSent, start)
	}
	recent(t, "beta last_received", listedRoute(t, bedB, "alpha").LastReceived, start)

	mustNodeCLI(t, bedB, "worker", "send", "recado://alpha/asker", "back")
	recent(t, "beta last_sent", listedRoute(t, bedB, "alpha").LastSent, start)
	recent(t, "alpha last_received", listedRoute(t, bedA, "beta").LastReceived, start)

	out, _ = mustNodeCLI(t, bedA, "", "machine", "ls")
	lines = strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[1])
	if len(f) != 6 {
		t.Fatalf("row = %q", lines[1])
	}
	for _, age := range f[4:] {
		if d, err := time.ParseDuration(age); err != nil || d > time.Minute {
			t.Errorf("row = %q, want ages in seconds", lines[1])
		}
	}
}

func peerRecord(t *testing.T, node *listenerNode, name string) machine.Peer {
	t.Helper()
	p, err := node.reg.LookupPeer(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// old is a time no delivery in a test can note.
var old = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

const oldText = "2020-01-02T03:04:05Z"

// age sets both of the times a node has for a Peer to old.
func age(t *testing.T, bed *listenerBed, peerID string) {
	t.Helper()
	for _, d := range []store.Direction{store.Sent, store.Received} {
		if err := bed.st.NoteReached(peerID, d, old); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMachineLsKeepsItsTimeWhenAPeerIsOffUntilTheHeldMessageArrives(t *testing.T) {
	bedA, bedB := routePair(t)

	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "held")
	if m := listedRoute(t, bedA, "beta"); m.LastSent != "" || m.LastReceived != "" {
		t.Errorf("after a failed try: %+v, want no times", m)
	}
	age(t, bedA, "beta1111")
	mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "held too")
	if m := listedRoute(t, bedA, "beta"); m.LastSent != oldText {
		t.Errorf("after another failed try: last_sent = %q, want %s", m.LastSent, oldText)
	}

	start := time.Now()
	startPeerListener(t, bedB)
	// The process the held send left behind delivers the messages.
	waitListenerFor(t, "alpha to note the delivery", func() bool {
		return listedRoute(t, bedA, "beta").LastSent != oldText
	})
	recent(t, "alpha last_sent", listedRoute(t, bedA, "beta").LastSent, start)
}

func TestMachineLsCountsARefusedMessageBothWays(t *testing.T) {
	bedA, bedB := routePair(t)
	startPeerListener(t, bedB)

	start := time.Now()
	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/nobody", "lost")
	if err == nil || !strings.Contains(out, "refused") {
		t.Fatalf("send to an unknown agent = %s, %v; want a refusal", out, err)
	}
	recent(t, "alpha last_sent", listedRoute(t, bedA, "beta").LastSent, start)
	recent(t, "beta last_received", listedRoute(t, bedB, "alpha").LastReceived, start)
}

func TestMachineLsCountsADroppedRepeat(t *testing.T) {
	bedA, bedB := routePair(t)
	startPeerListener(t, bedB)
	env, err := envelope.New(addr.Local("asker"), addr.Local("worker"), envelope.KindMessage, "once", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := peer.Client{Key: bedA.node.key, SelfID: bedA.node.id}
	send := func() {
		t.Helper()
		if res := client.Send(context.Background(), peerRecord(t, bedA.node, "beta"), env); res.Outcome != peer.Stored {
			t.Fatalf("send = %+v, want stored", res)
		}
	}
	send()
	age(t, bedB, "alpha1111")

	start := time.Now()
	send()
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 {
		t.Fatalf("beta has %d messages, want the repeat dropped", len(msgs))
	}
	recent(t, "beta last_received", listedRoute(t, bedB, "alpha").LastReceived, start)
}

func TestMachineLsTimesBelongToThePermanentID(t *testing.T) {
	bedA, _ := routePair(t)
	age(t, bedA, "beta1111")
	record := peerRecord(t, bedA.node, "beta")

	record.ID = "beta2222"
	if err := bedA.node.reg.SetPeer(record); err != nil {
		t.Fatal(err)
	}
	if m := listedRoute(t, bedA, "beta"); m.Route != "direct" || m.LastSent != "" || m.LastReceived != "" {
		t.Errorf("pinned with another id: %+v, want no times", m)
	}
}

func TestMachineRmForgetsItsTimes(t *testing.T) {
	bedA, _ := routePair(t)
	age(t, bedA, "beta1111")
	record := peerRecord(t, bedA.node, "beta")

	mustNodeCLI(t, bedA, "", "machine", "rm", "beta")
	if err := bedA.node.reg.SetPeer(record); err != nil {
		t.Fatal(err)
	}
	if m := listedRoute(t, bedA, "beta"); m.LastSent != "" || m.LastReceived != "" {
		t.Errorf("pinned again after removal: %+v, want no times", m)
	}
}

func TestDeliveryGoesOnWhenItsTimeCannotBeWritten(t *testing.T) {
	bedA, bedB := routePair(t)
	// A file where the directory of times goes, on both sides.
	for _, bed := range []*listenerBed{bedA, bedB} {
		if err := os.WriteFile(filepath.Join(bed.node.state, "reached"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	startPeerListener(t, bedB)

	_, errOut := mustNodeCLI(t, bedA, "asker", "send", "recado://beta/worker", "still there")
	if errOut != "" {
		t.Errorf("send stderr = %q, want nothing", errOut)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 1 {
		t.Errorf("beta has %d messages, want 1", len(msgs))
	}
	if held, err := bedA.st.HeldForPeer("beta1111"); err != nil || len(held) != 0 {
		t.Errorf("held queue = %+v, %v; want empty", held, err)
	}
	if m := listedRoute(t, bedA, "beta"); m.LastSent != "" {
		t.Errorf("%+v, want no last_sent", m)
	}
}

func TestMachineLsAfterTwoDeliveriesAtOnce(t *testing.T) {
	bedA, bedB := routePair(t)
	startPeerListener(t, bedB)

	start := time.Now()
	var wg sync.WaitGroup
	for _, who := range []string{"one", "two"} {
		wg.Go(func() {
			if out, err := runPeerCLI(t, bedA, who, "", "send", "recado://beta/worker", who); err != nil {
				t.Errorf("send %s: %v: %s", who, err, out)
			}
		})
	}
	wg.Wait()
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 2 {
		t.Errorf("beta has %d messages, want 2", len(msgs))
	}
	recent(t, "alpha last_sent", listedRoute(t, bedA, "beta").LastSent, start)
	recent(t, "beta last_received", listedRoute(t, bedB, "alpha").LastReceived, start)
}

func TestMachineLsOfAMachineThatIsNotAPeer(t *testing.T) {
	a, _ := newTestApp(t, false)
	writeMachinesFile(t, a.Machines.Path, "[machines.rpi]\nkind = \"ssh\"\ntarget = \"pi@rpi\"\n")

	want := `{
  "machines": [
    {
      "name": "rpi",
      "kind": "ssh",
      "target": "pi@rpi",
      "route": "command"
    }
  ]
}
`
	if out := mustExec(t, a, "", "machine", "ls", "--json"); out != want {
		t.Errorf("machine ls --json = %s, want %s", out, want)
	}
	out := mustExec(t, a, "", "machine", "ls")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if got, want := strings.Join(strings.Fields(lines[len(lines)-1]), " "), "rpi ssh pi@rpi command - -"; got != want {
		t.Errorf("row = %q, want %q", got, want)
	}
	if _, err := os.Stat(a.Root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("machine ls made the state directory: %v", err)
	}
}

func TestMachineLsWithNoMachinesListsNoneInJSON(t *testing.T) {
	node := newListenerNode(t, "alpha", "alpha1111", "")
	bed := newListenerBed(t, node)
	out, _ := mustNodeCLI(t, bed, "", "machine", "ls", "--json")
	if got, want := strings.Join(strings.Fields(out), ""), `{"machines":[]}`; got != want {
		t.Errorf("machine ls --json = %s, want %s", got, want)
	}
}
