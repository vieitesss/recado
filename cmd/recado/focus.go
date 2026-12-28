package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/focus"
)

func (a *app) newFocusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "focus AGENT",
		Short: "Show an agent's terminal in the Rex app",
		Long: `Show a local agent's terminal in the owner's Rex app, so its owner can jump to it.

AGENT is an agent id, the name recado agents shows, a unique id prefix or
suffix, or recado://local/<id>. recado focuses the agent's Rex block and makes
the Rex app show its session, with the block's window in front. It never starts,
closes, types into or messages anything.

With several Rex apps connected, recado uses the only one attached to the
agent's session; otherwise set REX_CLIENT to choose one.`,
		Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			to, err := addr.Parse(args[0])
			if err != nil {
				return usage(err)
			}
			res, err := a.focusAgent(cmd.Context(), to)
			if err != nil {
				return err
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Agent   string `json:"agent"`
					Name    string `json:"name,omitempty"`
					Block   string `json:"block"`
					Session string `json:"session"`
					Client  string `json:"client"`
				}{res.Agent, res.Name, res.Block, res.Session, res.Client})
			}
			label := res.Name
			if label == "" {
				label = res.Agent
			}
			line := "focused " + label
			if res.Name != "" && res.Name != res.Agent {
				line = fmt.Sprintf("focused %s (%s)", res.Name, res.Agent)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), line)
			return err
		}),
	}
}

// focusAgent runs the lookup and Rex jump for an already parsed address.
// The focus command and the TUI's Enter share it.
func (a *app) focusAgent(ctx context.Context, to addr.Address) (focus.Result, error) {
	if !to.IsLocal() {
		return focus.Result{}, fmt.Errorf("agent %s is on Machine %s; recado can't show agents of other Machines yet",
			focus.Clean(to.Agent), focus.Clean(to.Machine))
	}
	st, err := a.storeForLookup()
	if err != nil {
		return focus.Result{}, err
	}
	ag, err := st.ResolveRecipient(to.Agent)
	if err != nil {
		return focus.Result{}, err
	}
	if !ag.Live() {
		label := focus.Clean(ag.Name)
		if label == "" {
			label = focus.Clean(ag.ID)
		}
		return focus.Result{}, fmt.Errorf("agent %s is gone", label)
	}
	return focus.Jump(ctx, focus.Target{
		ID:    ag.ID,
		Name:  ag.Name,
		Block: ag.RexBlock,
	}, os.Getenv("REX_CLIENT"), a.focusRex)
}
