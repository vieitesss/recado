package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
)

type unpinned struct {
	Name     string `json:"name"`
	Unpinned bool   `json:"unpinned"`
	// Run is the command left for the owner to run on the other machine.
	Run string `json:"run,omitempty"`
}

func (a *app) newMachineUnpinCmd() *cobra.Command {
	var asked bool
	cmd := &cobra.Command{
		Use: "unpin NAME", Short: "Reach a Peer the way it was reached before pinning", Args: cobra.ExactArgs(1),
		Long: `Unpin a Peer, named by NAME or by its permanent id, so that both machines reach
each other as before they were pinned. Messages held for it go that way, oldest
first. recado machine add pins it again.

With a command prefix for NAME, this unpins the other side over it and then this
one. Without one it unpins here and prints the command to run there.`,
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			p, err := r.LookupPeer(args[0])
			if errors.Is(err, machine.ErrUnknownPeer) {
				p, err = r.LookupPeerByID(args[0])
			}
			if errors.Is(err, machine.ErrUnknownPeer) {
				return a.alreadyUnpinned(cmd, r, args[0], asked)
			}
			if err != nil {
				return err
			}
			return a.unpin(cmd, r, p, asked)
		}),
	}
	// Set by the other side's unpin, which unpins itself.
	cmd.Flags().BoolVar(&asked, "asked", false, "the other machine asked")
	_ = cmd.Flags().MarkHidden("asked")
	return cmd
}

// prefixed reports whether there is a command prefix for the machine name.
func prefixed(r *machine.Registry, name string) (bool, error) {
	_, err := r.Lookup(name)
	if errors.Is(err, machine.ErrUnknownMachine) {
		return false, nil
	}
	return err == nil, err
}

// unpin drops the pin of p once what is held for it is on the old route.
func (a *app) unpin(cmd *cobra.Command, r *machine.Registry, p machine.Peer, asked bool) error {
	svc, err := a.service()
	if err != nil {
		return err
	}
	svc.Warn, svc.Store.Warn = cmd.ErrOrStderr(), cmd.ErrOrStderr()
	command, err := prefixed(r, p.Name)
	if err != nil {
		return err
	}
	again := fmt.Sprintf("run recado machine unpin %s again", p.Name)
	release, err := a.lockHeldSender(p.ID)
	if err != nil {
		return fmt.Errorf("the %s machine was not unpinned, as %w; %s", p.Name, err, again)
	}
	defer release()
	if command && !asked {
		if err := a.askToUnpin(r, p); err != nil {
			return sanitizedError{fmt.Errorf("the %s machine was not unpinned here: %w; %s", p.Name, err, again)}
		}
	}
	drop := func() error { return r.Unpin(p.Name) }
	var moved int
	if command {
		moved, err = svc.MoveHeldToCommand(p, drop)
	} else {
		moved, err = svc.MoveHeldToOutbox(p.ID, drop)
	}
	if err != nil {
		left, lerr := svc.Store.HeldForPeer(p.ID)
		if lerr != nil {
			return errors.Join(err, lerr)
		}
		return sanitizedError{fmt.Errorf("the %s machine was not unpinned, and %s left: %w; %s", p.Name, heldMessages(len(left), "is", "are"), err, again)}
	}
	if moved > 0 {
		way := "the Outbox"
		if command {
			way = "its command prefix"
		}
		remark(cmd, "moved %s for machine %q to %s\n", heldMessages(moved, "", ""), p.Name, way)
	}
	return a.printUnpinned(cmd, r, p.Name, command, asked)
}

func heldMessages(n int, one, many string) string {
	word, verb := "messages", many
	if n == 1 {
		word, verb = "message", one
	}
	if verb != "" {
		verb = " " + verb
	}
	return fmt.Sprintf("%d held %s%s", n, word, verb)
}

// askToUnpin has the machine p, reached over its command prefix, unpin this
// one.
func (a *app) askToUnpin(r *machine.Registry, p machine.Peer) error {
	client := remote.Client{Machines: r, IdentifyTimeout: a.peerTimeout, UnpinTimeout: a.unpinTimeout}
	identity, err := client.PeerIdentity(p.Name)
	if err == nil && identity.ID != "" && identity.ID != p.ID {
		return fmt.Errorf("its command reaches a different machine, with id %q and not %q", identity.ID, p.ID)
	}
	var self string
	if err == nil {
		self, err = r.SelfID()
	}
	if err == nil {
		err = client.Unpin(p.Name, self)
	}
	if errors.Is(err, remote.ErrPeerTooOld) {
		return fmt.Errorf("update recado on %s: %w", p.Name, err)
	}
	return err
}

// alreadyUnpinned finishes an unpin of arg, which is no Peer: it was unpinned
// before, or there is no such machine.
func (a *app) alreadyUnpinned(cmd *cobra.Command, r *machine.Registry, arg string, asked bool) error {
	upstreams, err := r.ListUpstreams()
	if err != nil {
		return err
	}
	for _, u := range upstreams {
		if u.Name != arg && u.ID != arg {
			continue
		}
		// An unpin cut short leaves messages the Outbox already has.
		svc, err := a.service()
		if err != nil {
			return err
		}
		release, err := a.lockHeldSender(u.ID)
		if err != nil {
			return fmt.Errorf("the %s machine is unpinned, but %w; run recado machine unpin %s again", u.Name, err, u.Name)
		}
		defer release()
		if _, err := svc.MoveHeldToOutbox(u.ID, func() error { return nil }); err != nil {
			return err
		}
		remark(cmd, "machine %q is already unpinned\n", u.Name)
		return a.printUnpinned(cmd, r, u.Name, false, asked)
	}
	command, err := prefixed(r, arg)
	if err != nil {
		return err
	}
	if !command && !asked {
		return usagef("%v %q", machine.ErrUnknownPeer, arg)
	}
	if !asked {
		remark(cmd, "machine %q is already unpinned\n", arg)
	}
	return a.printUnpinned(cmd, r, arg, command, asked)
}

// printUnpinned does what follows the pin being gone and says so.
func (a *app) printUnpinned(cmd *cobra.Command, r *machine.Registry, name string, command, asked bool) error {
	out := unpinned{Name: name, Unpinned: true}
	if command {
		a.enrollLiveSenders(cmd, name)
	} else if !asked {
		self, err := r.SelfID()
		if err != nil {
			return err
		}
		out.Run = "recado machine unpin " + self
	}
	if jsonFlag(cmd) {
		return printJSON(cmd.OutOrStdout(), out)
	}
	if out.Run != "" {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "to unpin the other side, run on machine %q:\n%s\n", name, out.Run)
		return err
	}
	return nil
}

// enrollLiveSenders starts the Relay that brings back what the machine name has
// for the agents here, as a send to it does.
func (a *app) enrollLiveSenders(cmd *cobra.Command, name string) {
	svc, err := a.service()
	if err == nil {
		relay := a.relayFor(svc)
		agents, _, lerr := svc.Store.List(nil)
		for _, agent := range agents {
			relay.EnrollLive(name, addr.Local(agent.ID))
		}
		err = lerr
	}
	if err != nil {
		remark(cmd, "warning: replies from %s may not arrive by themselves: %v\n", name, err)
	}
}
