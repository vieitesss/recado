package main

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/envelope"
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
			// Held messages go first: a rm that is killed or fails leaves the
			// machine there to run it again.
			if peerErr == nil {
				// No send may deliver a message whose sender is being told
				// that it was dropped.
				release, err := a.lockHeldSender(peer.ID)
				if err != nil {
					return fmt.Errorf("the %s machine was not removed, as %w; run recado machine rm %s again", args[0], err, args[0])
				}
				defer release()
				if err := a.dropHeldForPeer(cmd, args[0], peer); err != nil {
					return fmt.Errorf("the %s machine was not removed, as not all its held messages could be dropped: %w; run recado machine rm %s again", args[0], err, args[0])
				}
			}
			if err := r.Remove(args[0]); err != nil {
				return err
			}
			// Sends that ran meanwhile may have held more.
			if peerErr == nil {
				if err := a.dropHeldForPeer(cmd, args[0], peer); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s machine was removed, but its held messages could not be dropped: %v\n", args[0], err)
				}
				a.forgetReached(cmd, args[0], peer)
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
			upstreams, err := r.ListUpstreams()
			if err != nil {
				return err
			}
			for _, u := range upstreams {
				list = append(list, machine.Machine{Name: u.Name, Kind: upstreamKind, Target: u.ID})
			}
			sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
			rows := a.routes(list, peers)
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Machines []listedMachine `json:"machines"`
				}{rows})
			}
			if len(rows) == 0 {
				return nil
			}
			t := newTable(cmd.OutOrStdout(), "NAME", "KIND", "TARGET", "ROUTE", "LAST SENT", "LAST RECEIVED")
			for _, m := range rows {
				t.row(m.Name, m.Kind, m.Target, m.Route, m.sentAge, m.receivedAge)
			}
			return t.Flush()
		}),
	})
	cmd.AddCommand(a.newMachineIdentifyCmd(), a.newMachinePinCmd(), a.newMachineUnpinCmd(), a.newMachineCheckCmd())
	return cmd
}

// senderWait is how long machine rm and unpin wait for a send to a Peer to end.
const senderWait = 5 * time.Second

// lockHeldSender waits for the lock that allows one process at a time to send
// to a Peer.
func (a *app) lockHeldSender(peerID string) (release func(), err error) {
	svc, err := a.service()
	if err != nil {
		return nil, err
	}
	// The background sender gives up its try while the removal is marked.
	unmark, err := svc.Store.MarkHeldRemoval(peerID)
	if err != nil {
		return nil, fmt.Errorf("its held messages could not be locked: %w", err)
	}
	deadline := time.Now().Add(senderWait)
	for {
		release, ok, err := svc.Store.TryLockHeldSender(peerID)
		if err != nil {
			unmark()
			return nil, fmt.Errorf("its held messages could not be locked: %w", err)
		}
		if ok {
			return func() { release(); unmark() }, nil
		}
		if time.Now().After(deadline) {
			unmark()
			return nil, errors.New("messages are being sent to it")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// dropHeldForPeer drops the messages held for a Peer and tells their senders.
func (a *app) dropHeldForPeer(cmd *cobra.Command, name string, p machine.Peer) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	svc.Store.Warn = cmd.ErrOrStderr()
	reason := fmt.Sprintf("machine %q was removed", name)
	dropped, err := svc.Store.DropHeldForPeer(p.ID, func(env envelope.Envelope) {
		svc.NotifyUndeliverable(env, name, reason)
	})
	if dropped > 0 {
		word := "messages"
		if dropped == 1 {
			word = "message"
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "dropped %d held %s for machine %q\n", dropped, word, name)
	}
	return err
}
