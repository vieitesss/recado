package main

import (
	"fmt"
	"io"
	"strings"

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
	r := relay.New(svc.Store, svc.Harnesses, svc.Machines)
	r.Delivery.Now, r.Delivery.OnHeld = svc.Now, svc.OnHeld
	r.Start, r.Now, r.StopWait, r.Hostname = a.startRelay, a.now, a.stopWait, a.hostname
	return r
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

// endOutboxFollows ends the outbox follow processes of this state directory,
// so that a Relay reconnects with the new binary. It only warns: a follow that
// cannot be ended does not fail setup.
func (a *app) endOutboxFollows(cmd *cobra.Command) {
	root, err := a.storeRoot()
	if err != nil {
		return
	}
	follows, err := relay.EndOutboxFollows(root)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot end outbox follows: %v\n", err)
		return
	}
	var ended []string
	for _, follow := range follows {
		if follow.Err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", follow.Err)
			continue
		}
		ended = append(ended, fmt.Sprint(follow.PID))
	}
	if len(ended) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "%-20s ended      %s\n", "Outbox", strings.Join(ended, " "))
	}
}

func (a *app) relay() (relay.Relay, error) {
	svc, err := a.service()
	if err != nil {
		return relay.Relay{}, err
	}
	return a.relayFor(svc), nil
}

func (a *app) relayWithWarn(w io.Writer) (relay.Relay, error) {
	svc, err := a.service()
	if err != nil {
		return relay.Relay{}, err
	}
	svc.Warn = w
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
