package main

import (
	"fmt"

	"github.com/spf13/cobra"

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

func (a *app) listener() (listener.Listener, error) {
	svc, err := a.service()
	if err != nil {
		return listener.Listener{}, err
	}
	l := listener.New(svc.Store, svc.Harnesses, svc.Machines)
	l.Start = a.startListener
	l.StopWait = a.stopWait
	return l, nil
}

// startPeerListenerIfWanted starts the hidden listener process when it has a
// port to open or held messages to send, unless one already holds the instance
// lock. It never fails or delays the calling hook or command.
func (a *app) startPeerListenerIfWanted(st *store.Store, machines *machine.Registry) {
	_ = a.peerListener(st, machines).EnsureRunning()
}

// wakePeerListener is startPeerListenerIfWanted for a session start and for a
// send that left its message held, which also make it try again.
func (a *app) wakePeerListener(st *store.Store, machines *machine.Registry) {
	_ = a.peerListener(st, machines).Wake()
}

func (a *app) peerListener(st *store.Store, machines *machine.Registry) listener.Listener {
	l := listener.New(st, a.Harnesses, machines)
	l.Start = a.startListener
	l.StopWait = a.stopWait
	return l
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
