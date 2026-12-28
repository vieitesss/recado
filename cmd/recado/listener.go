package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/listener"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func (a *app) newPeerListenerCmd() *cobra.Command {
	return &cobra.Command{
		Use:    listener.Command,
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			root, err := a.storeRoot()
			if err != nil {
				return err
			}
			machines, err := a.machineRegistry()
			if err != nil {
				return err
			}
			l := listener.New(store.At(root), a.Harnesses, machines)
			l.Start, l.StopWait = a.startListener, a.stopWait
			return l.Run(cmd.Context())
		}),
	}
}

func (a *app) listenerFor(svc *deliver.Service) listener.Listener {
	l := listener.New(svc.Store, svc.Harnesses, svc.Machines)
	l.Start = a.startListener
	l.StopWait = a.stopWait
	return l
}

func (a *app) listener() (listener.Listener, error) {
	svc, err := a.service()
	if err != nil {
		return listener.Listener{}, err
	}
	return a.listenerFor(svc), nil
}

// startPeerListenerIfWanted starts the hidden listener process when listen is
// set, a Peer is pinned and a local agent is live. It never fails or delays the
// calling hook or command.
func (a *app) startPeerListenerIfWanted(st *store.Store, machines *machine.Registry) {
	if _, ok, err := listener.Wanted(st, machines); err != nil || !ok {
		return
	}
	start := a.startListener
	if start == nil {
		start = func() error { return listener.Start(st.Root()) }
	}
	_ = start()
}

// replacePeerListener moves a running listener to this binary. It only warns:
// a listener that stays on the old one does not fail setup.
func (a *app) replacePeerListener(cmd *cobra.Command) {
	l, err := a.listener()
	var replaced bool
	if err == nil {
		replaced, err = l.Replace()
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot replace the peer listener: %v\n", err)
	}
	if replaced {
		fmt.Fprintf(cmd.OutOrStdout(), "%-20s replaced\n", "Peer listener")
	}
}
