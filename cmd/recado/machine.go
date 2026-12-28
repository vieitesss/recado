package main

import (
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
	cmd.AddCommand(&cobra.Command{
		Use: "add NAME KIND TARGET", Short: "Add a machine", Args: cobra.ExactArgs(3),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			if err := r.Add(args[0], args[1], args[2]); err != nil {
				return err
			}
			a.enrollMachineForCaller(args[0])
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), machine.Machine{Name: args[0], Kind: args[1], Target: args[2]})
			}
			return nil
		}),
	}, &cobra.Command{
		Use: "rm NAME", Short: "Remove a machine", Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			if err := r.Remove(args[0]); err != nil {
				return err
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
	return cmd
}
