package main

import (
	"context"
	"errors"
	"os"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/tui"
)

func (a *app) newTuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Watch the live agents on every machine",
		Long: `Watch the live agents on this machine and on every configured one, in a
read-only terminal view.

Agents are grouped by machine. Those waiting on the owner come first, with
Subagents nested under the agent that launched them, marked @MACHINE when
they run on another one. When a machine can't be reached, its heading says so
and its last known agents stay, dimmed. Machines added while the view is open
show the next time it starts. Up/down and j/k select, Enter opens the selected
agent's detail and esc goes back to the list, r refreshes, and q or ctrl+c
quits from either; esc on the list quits. The view needs a terminal on stdin
and stdout.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			in, inOK := cmd.InOrStdin().(*os.File)
			out, outOK := cmd.OutOrStdout().(*os.File)
			if !inOK || !outOK || !tui.IsTerminal(in) || !tui.IsTerminal(out) {
				return errors.New("tui needs a terminal on stdin and stdout")
			}
			lister := agents.Lister{Root: a.Root, Machines: a.Machines}
			remotes, err := a.tuiRemotes(cmd.Context(), lister)
			if err != nil {
				return err
			}
			return tui.Run(in, out, tui.LocalSource(lister), remotes...)
		}),
	}
}

// tuiRemotes is every configured Machine, for the view to read through lister.
func (a *app) tuiRemotes(ctx context.Context, lister agents.Lister) ([]tui.Remote, error) {
	registry, err := a.machineRegistry()
	if err != nil {
		return nil, err
	}
	machines, err := registry.List()
	if err != nil || len(machines) == 0 {
		return nil, err
	}
	// Without an id no agent there can name one here as its creator, so the view
	// loses nothing but that nesting.
	self, _ := registry.SelfID()
	lister.Machines = registry
	remotes := make([]tui.Remote, 0, len(machines))
	for _, m := range machines {
		remotes = append(remotes, tui.Remote{Machine: m.Name, Source: tui.RemoteSource(ctx, lister, m.Name, self)})
	}
	return remotes, nil
}
