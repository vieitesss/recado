package main

import (
	"errors"
	"os"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/tui"
)

func (a *app) newTuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Watch the live agents on this machine",
		Long: `Watch the live agents on this machine in a read-only terminal view.

Agents waiting on the owner come first, with idle Subagents nested under the
agent that launched them. Up/down and j/k select, r refreshes and q, esc or
ctrl+c quits. The view needs a terminal on stdin and stdout.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			in, inOK := cmd.InOrStdin().(*os.File)
			out, outOK := cmd.OutOrStdout().(*os.File)
			if !inOK || !outOK || !tui.IsTerminal(in) || !tui.IsTerminal(out) {
				return errors.New("tui needs a terminal on stdin and stdout")
			}
			lister := agents.Lister{Root: a.Root, Machines: a.Machines}
			return tui.Run(tui.LocalSource(lister), in, out)
		}),
	}
}
