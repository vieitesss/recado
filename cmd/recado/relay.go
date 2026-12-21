package main

import (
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
	return relay.Relay{Delivery: svc, Start: a.startRelay, Now: a.now, Hostname: a.hostname}
}

func (a *app) relay() (relay.Relay, error) {
	svc, err := a.service()
	if err != nil {
		return relay.Relay{}, err
	}
	return a.relayFor(svc), nil
}

func (a *app) enrollMachineForCaller(machine string) {
	self, ok, err := envAddr()
	if err != nil || !ok || !self.IsLocal() {
		return
	}
	svc, err := a.service()
	if err != nil {
		return
	}
	a.relayFor(svc).EnrollLive(machine, self)
}
