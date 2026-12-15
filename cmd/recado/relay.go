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
		return relay.Run(cmd.Context(), svc, args[0])
	})}
}

func (a *app) sender() (relay.Sender, error) {
	svc, err := a.service()
	if err != nil {
		return relay.Sender{}, err
	}
	return relay.Sender{Delivery: svc, Start: a.startRelay}, nil
}

// startDetachedRelay lets tests avoid starting a subprocess.
func (a *app) startDetachedRelay(root, machine string) error {
	if a.startRelay != nil {
		return a.startRelay(machine)
	}
	return relay.Start(root, machine)
}

// enrollConfiguredMachines records a live local agent for every configured
// machine and starts each relay whose lock is free. Enrollment failures do not
// fail the hook that triggered them.
func (a *app) enrollConfiguredMachines(svc *deliver.Service, id string) {
	if svc.Machines == nil {
		return
	}
	machines, err := svc.Machines.List()
	if err != nil {
		return
	}
	for _, m := range machines {
		_ = a.recordRelaySender(svc.Store.Root(), m.Name, id)
	}
}

// enrollMachineForCaller records the local agent named by RECADO_ADDR, when it
// is live, as a sender for machine and starts the relay if its lock is free.
func (a *app) enrollMachineForCaller(machine string) {
	self, ok, err := envAddr()
	if err != nil || !ok || !self.IsLocal() {
		return
	}
	st, err := a.store()
	if err != nil {
		return
	}
	agent, err := st.Lookup(self.Agent)
	if err != nil || !agent.Live() {
		return
	}
	_ = a.recordRelaySender(st.Root(), machine, agent.ID)
}

func (a *app) recordRelaySender(root, machine, id string) error {
	return relay.RecordSender(root, machine, id, func() error {
		return a.startDetachedRelay(root, machine)
	})
}
