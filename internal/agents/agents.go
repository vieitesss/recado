// Package agents lists the agents of this Machine or of a configured one, with
// their Rex sessions.
package agents

import (
	"fmt"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

// Agent describes an agent on any Machine, as `recado agents --json` prints it.
// Older recados on other Machines read that JSON.
type Agent struct {
	ID         string `json:"id"`
	Address    string `json:"address"`
	Name       string `json:"name,omitempty"`
	Harness    string `json:"harness"`
	PID        int    `json:"pid"`
	Live       bool   `json:"live"`
	State      string `json:"state,omitempty"`
	CWD        string `json:"cwd,omitempty"`
	RexSession string `json:"rex_session,omitempty"`
	RexBlock   string `json:"rex_block,omitempty"`
	RexLabel   string `json:"rex_label,omitempty"`
}

// Lister says where a listing reads from. The zero Lister reads what the recado
// command reads.
type Lister struct {
	Root     string            // state directory; empty is store.DefaultRoot
	Machines *machine.Registry // nil is machine.Default
	Rex      Rex
}

// List returns the agents of the Machine named machineName, where "" and
// addr.LocalMachine are this one, and the gone ones only withGone. An agent of
// this Machine whose registry entry is damaged is left out and its
// *store.DamagedError is in damaged.
func (l Lister) List(machineName string, withGone bool) (list []Agent, damaged []error, err error) {
	if machineName == "" || machineName == addr.LocalMachine {
		list, damaged, err = l.local(withGone)
	} else {
		list, err = l.remote(machineName, withGone)
	}
	if err != nil {
		return nil, nil, err
	}
	shown := make([]Agent, 0, len(list))
	for _, a := range list {
		if !a.Live {
			if !withGone {
				continue
			}
			a.State = ""
		}
		shown = append(shown, a)
	}
	return shown, damaged, nil
}

func (l Lister) local(withGone bool) ([]Agent, []error, error) {
	root := l.Root
	if root == "" {
		var err error
		if root, err = store.DefaultRoot(); err != nil {
			return nil, nil, err
		}
	}
	st, err := store.Open(root)
	if err != nil {
		return nil, nil, err
	}
	var archived func(string) bool
	if withGone {
		archived = store.Every
	}
	entries, damaged, err := st.List(archived)
	if err != nil {
		return nil, nil, err
	}
	sessions := l.Rex.sessions(entries)
	list := make([]Agent, 0, len(entries))
	for _, e := range entries {
		list = append(list, Agent{
			ID: e.ID, Address: addr.Local(e.ID).String(), Name: e.Display, Harness: e.Harness,
			PID: e.PID, Live: e.Live(), State: string(e.State), CWD: e.CWD,
			RexSession: sessions[e.ID].ID, RexBlock: e.RexBlock, RexLabel: sessions[e.ID].Label,
		})
	}
	return list, damaged, nil
}

// remote asks machineName's recado, whose registry decides liveness, names and
// Rex labels.
func (l Lister) remote(machineName string, withGone bool) ([]Agent, error) {
	registry := l.Machines
	if registry == nil {
		var err error
		if registry, err = machine.Default(); err != nil {
			return nil, err
		}
	}
	var flags []string
	if withGone {
		flags = append(flags, "--all")
	}
	var response struct {
		Agents []Agent `json:"agents"`
	}
	if err := (remote.Client{Machines: registry}).Query(machineName, &response, "agents", flags...); err != nil {
		return nil, err
	}
	for i := range response.Agents {
		id := response.Agents[i].ID
		if !addr.ValidID(id) {
			return nil, fmt.Errorf("machine %q: invalid agents response: agent id %q", machineName, id)
		}
		response.Agents[i].Address = addr.Address{Machine: machineName, Agent: id}.String()
	}
	return response.Agents, nil
}
