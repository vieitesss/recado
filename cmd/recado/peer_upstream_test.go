package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// launched is a Subagent on beta whose Manager is on alpha, the two machines
// Peers, as after a launch: the Manager's address is the recado+upstream:// one.
type launched struct {
	alpha, beta *listenerNode
	bedA, bedB  *listenerBed
	manager     string // the Manager's address as the Subagent holds it
	question    string // the id of the Manager's question in the Subagent's Mailbox
}

func newLaunched(t *testing.T) launched {
	t.Helper()
	l := launched{
		alpha: newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t)),
		beta:  newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t)),
	}
	l.alpha.pin(l.beta)
	l.beta.pin(l.alpha)
	l.bedA, l.bedB = newListenerBed(t, l.alpha), newListenerBed(t, l.beta)
	l.bedA.register("manager", os.Getpid())
	l.bedB.register("worker", os.Getpid())
	l.manager = "recado+upstream://alpha1111/manager"
	l.question = deliverFromUpstream(t, l.bedB, l.manager, "worker", "how far?")
	return l
}

// deliverFromUpstream stores a question in agent's Mailbox the way a command
// prefix brings one, from an Upstream address, and returns its id.
func deliverFromUpstream(t *testing.T, bed *listenerBed, from, agent, body string) string {
	t.Helper()
	sender, err := addr.Parse(from)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(sender, addr.Local(agent), envelope.KindQuestion, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	mustPeerCLI(t, bed, "", string(line)+"\n", "deliver")
	return env.ID
}

// reportAskReply sends the Manager a report, an ask and a reply, and returns
// what each command printed.
func (l launched) reportAskReply(t *testing.T) (ids, states []string) {
	t.Helper()
	for _, args := range [][]string{
		{"send", l.manager, "done", "--kind", "complete", "--meta", "stage=build"},
		{"ask", l.manager, "may I?"},
		{"reply", l.question, "half way"},
	} {
		out, _ := mustNodeCLI(t, l.bedB, "worker", append(args, "--json")...)
		res := decode[sent](t, out)
		ids, states = append(ids, res.ID), append(states, res.State)
	}
	return ids, states
}

// assertArrived fails unless the Manager holds the report, ask and reply, each
// once and in order, sent directly.
func (l launched) assertArrived(t *testing.T, ids []string) {
	t.Helper()
	msgs := storedMessages(t, l.bedA, "manager")
	var got, kinds []string
	for _, m := range msgs {
		got, kinds = append(got, m.Envelope.ID), append(kinds, m.Envelope.Kind)
		if from := m.Envelope.From.String(); from != "recado://beta/worker" {
			t.Errorf("message %s is from %q, want recado://beta/worker", m.Envelope.ID, from)
		}
	}
	wantKinds := []string{"complete", envelope.KindQuestion, envelope.KindAnswer}
	if !slices.Equal(got, ids) || !slices.Equal(kinds, wantKinds) {
		t.Errorf("Manager holds %v of kinds %v, want %v of kinds %v", got, kinds, ids, wantKinds)
	}
	if len(msgs) == 3 && msgs[2].Envelope.ReplyTo != l.question {
		t.Errorf("answer replies to %q, want %q", msgs[2].Envelope.ReplyTo, l.question)
	}
	assertNoRelayFor(t, l.beta)
}

func TestUpstreamAddressOfAPinnedPeerGoesStraightToIt(t *testing.T) {
	l := newLaunched(t)
	startPeerListener(t, l.bedA)

	ids, states := l.reportAskReply(t)
	if !slices.Equal(states, []string{"", "", ""}) {
		t.Errorf("states = %q, want all stored", states)
	}
	l.assertArrived(t, ids)
}

func TestUpstreamAddressOfAPinnedPeerThatIsOffIsHeldUntilItIsBack(t *testing.T) {
	l := newLaunched(t)
	stopAtCleanup(t, l.bedB.bin)

	ids, states := l.reportAskReply(t)
	if !slices.Equal(states, []string{"held", "held", "held"}) {
		t.Errorf("states = %q, want all held", states)
	}
	assertNoRelayFor(t, l.beta)

	startPeerListener(t, l.bedA)
	waitListenerFor(t, "the held messages to leave the queue", func() bool {
		held, err := l.bedB.st.HeldForPeer(l.alpha.id)
		return err == nil && len(held) == 0
	})
	l.assertArrived(t, ids)
}

// A machine that was pinned still has the messages its Outbox took before: the
// Relay brings those, and what is sent afterwards goes direct.
func TestOutboxMessagesFromBeforePinningStillArriveOnce(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	rpi := newListenerNode(t, "rpi", "rpi1111", listenerLoopbackAddr(t))
	bedA, bedR := newListenerBed(t, alpha), newListenerBed(t, rpi)
	bedA.register("manager", os.Getpid())
	bedR.register("worker", os.Getpid())
	manager := "recado+upstream://alpha1111/manager"
	mustNodeCLI(t, bedR, "worker", "send", manager, "before pinning")

	if err := alpha.reg.Add("rpi", "ssh", "rpi"); err != nil {
		t.Fatal(err)
	}
	alpha.pin(rpi)
	rpi.pin(alpha)
	ssh := fmt.Sprintf(`#!/bin/sh
while [ "$1" != recado ]; do shift; done
shift
export RECADO_STATE_DIR=%s XDG_CONFIG_HOME=%s
exec %s "$@"
`, shellQuote(rpi.state), shellQuote(rpi.configDir), shellQuote(bedR.bin))
	path := t.TempDir()
	if err := writeExecutable(filepath.Join(path, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	bedA.env = envWith(bedA.env, map[string]string{"PATH": path + ":" + os.Getenv("PATH")})
	startPeerListener(t, bedA)
	mustNodeCLI(t, bedR, "worker", "send", manager, "after pinning")

	mustNodeCLI(t, bedA, "", "relay", "rpi")
	mustNodeCLI(t, bedA, "", "relay", "rpi")

	var bodies []string
	for _, m := range storedMessages(t, bedA, "manager") {
		bodies = append(bodies, m.Envelope.Body)
	}
	slices.Sort(bodies)
	if want := []string{"after pinning", "before pinning"}; !slices.Equal(bodies, want) {
		t.Errorf("Manager holds %q, want each of %q once", bodies, want)
	}
}

func TestUpstreamAddressOfAMachineThatIsNotAPeerStaysInTheOutbox(t *testing.T) {
	l := newLaunched(t)
	mustNodeCLI(t, l.bedB, "worker", "send", "recado+upstream://alpha/manager", "a Peer's name is not an id")
	mustNodeCLI(t, l.bedB, "worker", "send", "recado+upstream://host/manager", "not a Peer")

	batch, err := l.bedB.st.ReadOutbox(0, []string{"alpha", "host"})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 2 {
		t.Errorf("Outbox holds %d records, want 2", len(batch.Records))
	}
	if held, err := l.bedB.st.ListHeld(); err != nil || len(held) != 0 {
		t.Errorf("held = %+v, %v; want none", held, err)
	}
}
