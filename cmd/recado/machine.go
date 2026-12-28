package main

import (
	"errors"
	"fmt"
	"sort"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/relay"
)

func (a *app) machineRegistry() (*machine.Registry, error) {
	if a.Machines != nil {
		return a.Machines, nil
	}
	return machine.Default()
}

func (a *app) newMachineCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "machine", Short: "Manage remote machines"}
	var as string
	add := &cobra.Command{
		Use: "add NAME KIND TARGET", Short: "Add a machine", Args: cobra.ExactArgs(3),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			if as != "" {
				if err := machine.ValidatePeerName(as); err != nil {
					return usagef("--as: %v", err)
				}
			}
			if err := ensureMachine(r, args[0], args[1], args[2]); err != nil {
				return err
			}
			a.enrollMachineForCaller(args[0])
			pinned, err := a.tryPinMachine(cmd, r, args[0], args[1], args[2], as)
			if err != nil {
				return err
			}
			if pinned {
				if st, err := a.storeForLookup(); err == nil {
					a.startPeerListenerIfWanted(st, r)
				}
			}
			peer := false
			if _, err := r.LookupPeer(args[0]); err == nil {
				peer = true
			} else if !errors.Is(err, machine.ErrUnknownPeer) {
				return err
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Name   string `json:"name"`
					Kind   string `json:"kind"`
					Target string `json:"target"`
					Peer   bool   `json:"peer"`
				}{args[0], args[1], args[2], peer})
			}
			return nil
		}),
	}
	add.Flags().StringVar(&as, "as", "", "name for this machine on the other side")
	cmd.AddCommand(add, &cobra.Command{
		Use: "rm NAME", Short: "Remove a machine", Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			peer, peerErr := r.LookupPeer(args[0])
			if err := r.Remove(args[0]); err != nil {
				return err
			}
			if peerErr == nil {
				a.dropHeldForPeer(cmd, args[0], peer)
			}
			// The machine is removed whatever becomes of its relay state.
			rl, err := a.relay()
			if err != nil {
				err = relay.Unreachable(args[0], err)
			} else {
				err = rl.Forget(args[0])
			}
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but %v\n", args[0], err)
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Name string `json:"name"`
				}{args[0]})
			}
			return nil
		}),
	}, &cobra.Command{
		Use: "ls", Short: "List machines", Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			list, err := r.List()
			if err != nil {
				return err
			}
			peers, err := r.ListPeers()
			if err != nil {
				return err
			}
			listed := map[string]bool{}
			for _, m := range list {
				listed[m.Name] = true
			}
			for _, p := range peers {
				if listed[p.Name] {
					continue
				}
				list = append(list, machine.Machine{Name: p.Name, Kind: "peer", Target: p.Address})
			}
			sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Machines []machine.Machine `json:"machines"`
				}{list})
			}
			if len(list) == 0 {
				return nil
			}
			t := newTable(cmd.OutOrStdout(), "NAME", "KIND", "TARGET")
			for _, m := range list {
				t.row(m.Name, m.Kind, m.Target)
			}
			return t.Flush()
		}),
	})
	cmd.AddCommand(a.newMachineIdentifyCmd(), a.newMachinePinCmd())
	return cmd
}

func (a *app) dropHeldForPeer(cmd *cobra.Command, name string, p machine.Peer) {
	st, err := a.storeForLookup()
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but its held messages could not be read: %v\n", name, err)
		return
	}
	st.Warn = cmd.ErrOrStderr()
	msgs, err := st.DropHeldForPeer(p.ID)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but its held messages could not be dropped: %v\n", name, err)
	}
	if len(msgs) == 0 {
		return
	}
	word := "messages"
	if len(msgs) == 1 {
		word = "message"
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "dropped %d held %s for machine %q\n", len(msgs), word, name)
	svc, err := a.service()
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but its senders could not be told: %v\n", name, err)
		return
	}
	reason := fmt.Sprintf("machine %q was removed", name)
	for _, m := range msgs {
		svc.NotifyUndeliverable(m.Envelope, name, reason)
	}
}
