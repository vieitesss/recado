// Package agents lists the agents of this Machine or of a configured one, with
// their Rex sessions.
package agents

import (
	"context"
	"fmt"
	"io"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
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
	LaunchedBy string `json:"launched_by,omitempty"`
	Model      string `json:"model,omitempty"`
	Started    string `json:"started,omitempty"`
	StateTS    string `json:"state_ts,omitempty"`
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
	Stderr   io.Writer // receives warnings from a remote agents command
}

// List returns the agents of the Machine named machineName, where "" and
// addr.LocalMachine are this one, and the gone ones only withGone. An agent of
// this Machine whose registry entry is damaged is left out and its
// *store.DamagedError is in damaged.
func (l Lister) List(machineName string, withGone bool) (list []Agent, damaged []error, err error) {
	return l.ListContext(context.Background(), machineName, withGone)
}

// ListContext is List, cancelling a remote listing when ctx ends.
func (l Lister) ListContext(ctx context.Context, machineName string, withGone bool) (list []Agent, damaged []error, err error) {
	if addr.IsLocalMachine(machineName) {
		list, damaged, err = l.local(ctx, withGone)
	} else {
		list, err = l.remote(ctx, machineName, withGone)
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
			a.StateTS = ""
		}
		shown = append(shown, a)
	}
	return shown, damaged, nil
}

func (l Lister) local(ctx context.Context, withGone bool) ([]Agent, []error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root := l.Root
	if root == "" {
		var err error
		if root, err = store.DefaultRoot(); err != nil {
			return nil, nil, err
		}
	}
	st := store.At(root)
	var archived func(string) bool
	if withGone {
		archived = store.Every
	}
	entries, damaged, err := st.List(archived)
	if err != nil {
		return nil, nil, err
	}
	shown := make([]store.Agent, 0, len(entries))
	for _, e := range entries {
		if withGone || e.Live() {
			shown = append(shown, e)
		}
	}
	entries = shown
	rexSessions := l.Rex.rexSessions(entries)
	list := make([]Agent, 0, len(entries))
	for _, e := range entries {
		started := ""
		if !e.Started.IsZero() {
			started = envelope.FormatTime(e.Started)
		}
		list = append(list, Agent{
			ID: e.ID, Address: addr.Local(e.ID).String(), Name: e.Display, Harness: e.Harness,
			PID: e.PID, Live: e.Live(), State: string(e.State), CWD: e.CWD,
			LaunchedBy: e.LaunchedBy, Model: e.Model, Started: started, StateTS: e.StateTS,
			RexSession: rexSessions[e.ID].ID, RexBlock: e.RexBlock, RexLabel: rexSessions[e.ID].Label,
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return list, damaged, nil
}

// remote asks machineName's recado, whose registry decides liveness, names and
// Rex labels.
func (l Lister) remote(ctx context.Context, machineName string, withGone bool) ([]Agent, error) {
	registry := l.Machines
	if registry == nil {
		var err error
		if registry, err = machine.Default(); err != nil {
			return nil, err
		}
	}
	var response struct {
		Agents []Agent `json:"agents"`
	}
	if err := (remote.Client{Machines: registry, Stderr: l.Stderr}).Agents(ctx, machineName, withGone, &response); err != nil {
		return nil, err
	}
	for i := range response.Agents {
		id := response.Agents[i].ID
		if !addr.ValidID(id) {
			return nil, remote.InvalidResponse(machineName, "agents", fmt.Errorf("agent id %q", id))
		}
		response.Agents[i].Address = addr.Address{Machine: machineName, Agent: id}.String()
	}
	return response.Agents, nil
}
