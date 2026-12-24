package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/relay"
)

func (a *app) newRelayCmd() *cobra.Command {
	return &cobra.Command{Use: "relay MACHINE", Short: "Relay replies from a machine", Args: cobra.ExactArgs(1), RunE: run(func(cmd *cobra.Command, args []string) error {
		svc, err := a.service()
		if err != nil {
			return err
		}
		return a.relayFor(svc).Run(cmd.Context(), args[0])
	})}
}

func (a *app) relayFor(svc *deliver.Service) relay.Relay {
	return relay.Relay{Delivery: svc, Start: a.startRelay, Now: a.now, StopWait: a.stopWait, Hostname: a.hostname}
}

// replaceRelays moves every running Relay to this binary. It only warns: a
// Relay that stays on the old one does not fail setup.
func (a *app) replaceRelays(cmd *cobra.Command) {
	r, err := a.relay()
	var replacements []relay.Replacement
	if err == nil {
		replacements, err = r.Replace()
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot replace running relays: %v\n", err)
	}
	for _, rep := range replacements {
		if rep.Err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", rep.Err)
			continue
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%-20s replaced   %s\n", "Relay", rep.Machine)
	}
}

func (a *app) relay() (relay.Relay, error) {
	svc, err := a.service()
	if err != nil {
		return relay.Relay{}, err
	}
	return a.relayFor(svc), nil
}

func (a *app) enrollMachineForCaller(machine string) {
	self, err := a.whoami()
	if err != nil || !self.IsLocal() {
		return
	}
	svc, err := a.service()
	if err != nil {
		return
	}
	a.relayFor(svc).EnrollLive(machine, self)
}
