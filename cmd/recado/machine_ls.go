package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
	"github.com/vieitesss/recado/internal/tui"
)

// listedMachine is a row of machine ls: a machine, how messages reach it and,
// for a Peer, when that last worked each way.
type listedMachine struct {
	machine.Machine
	Route        string `json:"route"`
	LastSent     string `json:"last_sent,omitempty"`
	LastReceived string `json:"last_received,omitempty"`

	sentAge, receivedAge string
}

// upstreamKind is the KIND machine ls gives a name kept from unpinning.
const upstreamKind = "upstream"

// routes says how messages reach each machine in list. It only reads files
// here.
func (a *app) routes(list []machine.Machine, peers []machine.Peer) []listedMachine {
	ids := map[string]string{}
	for _, p := range peers {
		ids[p.Name] = p.ID
	}
	// Without a state directory the times are unknown.
	st, _ := a.storeForLookup()
	now := time.Now()
	reached := func(peerID string, d store.Direction) (at, age string) {
		if st == nil {
			return "", "-"
		}
		t, ok := st.LastReached(peerID, d)
		if ok {
			at = t.UTC().Format(time.RFC3339)
		}
		return at, tui.FormatAge(now, t, ok)
	}
	out := []listedMachine{}
	for _, m := range list {
		row := listedMachine{Machine: m, Route: "command", sentAge: "-", receivedAge: "-"}
		if m.Kind == upstreamKind {
			row.Route = "outbox"
		} else if id, ok := ids[m.Name]; ok {
			row.Route = "direct"
			row.LastSent, row.sentAge = reached(id, store.Sent)
			row.LastReceived, row.receivedAge = reached(id, store.Received)
		}
		out = append(out, row)
	}
	return out
}

// forgetReached removes the times of a removed Peer.
func (a *app) forgetReached(cmd *cobra.Command, name string, p machine.Peer) {
	st, err := a.storeForLookup()
	if err == nil {
		err = st.ForgetReached(p.ID)
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but when it was last reached could not be forgotten: %v\n", name, err)
	}
}
