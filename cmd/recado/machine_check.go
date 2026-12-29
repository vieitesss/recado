package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/remote"
)

// The results of testing one direction.
const (
	checkOK        = "ok"
	checkNoAnswer  = "no_answer"
	checkRefused   = "refused"
	checkKey       = "key"
	checkNotPaired = "not_paired"
	checkNoListen  = "no_listen"
	checkFailed    = "failed"
	checkUntested  = "untested"
)

// probeTimeout bounds testing one connection.
const probeTimeout = 5 * time.Second

// localMachine is what the glossary calls the machine you are on.
const localMachine = "local"

func (a *app) newMachineCheckCmd() *cobra.Command {
	var asked bool
	cmd := &cobra.Command{
		Use: "check NAME", Short: "Test whether this machine and a Peer can reach each other", Args: cobra.ExactArgs(1),
		Long: `Test a Peer, named by NAME or by its permanent id, in both directions, and say
what blocks each one that fails. No message is sent and nothing is changed.

The way back is tested over the command prefix for NAME. Without one, this
prints the command to run there.

Exits 0 when every direction tested works, and 1 otherwise.`,
		RunE: run(func(cmd *cobra.Command, args []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			if asked {
				return a.checkForPeer(cmd, r, args[0])
			}
			report, err := a.checkPeer(cmd.Context(), r, args[0])
			if err != nil {
				return err
			}
			if jsonFlag(cmd) {
				err = printJSON(cmd.OutOrStdout(), report)
			} else {
				err = writeCheck(cmd.OutOrStdout(), report)
			}
			if err != nil {
				return err
			}
			for _, d := range report.Directions {
				if d.Result != checkOK && d.Result != checkUntested {
					return fmt.Errorf("the check of machine %q failed", report.Name)
				}
			}
			return nil
		}),
	}
	// Set by the other side's check, which wants only the way from here to it.
	cmd.Flags().BoolVar(&asked, "asked", false, "the other machine asked")
	_ = cmd.Flags().MarkHidden("asked")
	return cmd
}

// lookupPeerArg returns the Peer named by its name or its permanent id.
func lookupPeerArg(r *machine.Registry, arg string) (machine.Peer, error) {
	p, err := r.LookupPeer(arg)
	if errors.Is(err, machine.ErrUnknownPeer) {
		p, err = r.LookupPeerByID(arg)
	}
	return p, err
}

// checkForPeer answers another machine's check with the way from here to it.
func (a *app) checkForPeer(cmd *cobra.Command, r *machine.Registry, id string) error {
	self, err := r.SelfIDIfSet()
	if err != nil {
		return err
	}
	d := remote.CheckDirection{From: localMachine, To: id, Result: checkNotPaired}
	p, err := lookupPeerArg(r, id)
	switch {
	case err == nil:
		d, err = probe(cmd.Context(), r, p)
		if err != nil {
			return err
		}
	case !errors.Is(err, machine.ErrUnknownPeer):
		return err
	}
	return printJSON(cmd.OutOrStdout(), remote.CheckReport{Name: d.To, ID: self, Directions: []remote.CheckDirection{d}})
}

// probe tests the way from here to p. It only reads.
func probe(ctx context.Context, r *machine.Registry, p machine.Peer) (remote.CheckDirection, error) {
	d := remote.CheckDirection{From: localMachine, To: p.Name, Address: p.Address, Result: checkOK}
	key, err := peer.LoadExisting(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		d.Result, d.Error = checkKey, "this machine has no peer key"
		return d, nil
	}
	if err != nil {
		return d, err
	}
	err = (&peer.Client{Key: key}).Probe(ctx, p, probeTimeout)
	if err == nil {
		return d, nil
	}
	var netErr net.Error
	switch {
	case errors.Is(err, peer.ErrKey):
		d.Result = checkKey
	case errors.Is(err, syscall.ECONNREFUSED):
		d.Result = checkRefused
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		d.Result = checkNoAnswer
	default:
		d.Result = checkFailed
	}
	d.Error = terminalText(err.Error())
	return d, nil
}

// checkPeer tests both directions between here and the Peer named by arg.
func (a *app) checkPeer(ctx context.Context, r *machine.Registry, arg string) (remote.CheckReport, error) {
	p, err := lookupPeerArg(r, arg)
	if errors.Is(err, machine.ErrUnknownPeer) {
		name := terminalText(arg)
		add, err := addCommand(r, arg)
		if err != nil {
			return remote.CheckReport{}, err
		}
		if add == "" {
			add = "recado machine add " + name + " KIND TARGET"
		}
		return remote.CheckReport{Name: name, Directions: []remote.CheckDirection{{
			From: localMachine, To: name, Result: checkNotPaired,
			Advice: "pair it: run " + add + " in a terminal",
		}}}, nil
	}
	if err != nil {
		return remote.CheckReport{}, err
	}
	there, err := probe(ctx, r, p)
	if err != nil {
		return remote.CheckReport{}, err
	}
	back, err := a.checkBack(r, p)
	if err != nil {
		return remote.CheckReport{}, err
	}
	report := remote.CheckReport{Name: p.Name, Directions: []remote.CheckDirection{there, back}}
	add, err := addCommand(r, p.Name)
	if err != nil {
		return remote.CheckReport{}, err
	}
	for i := range report.Directions {
		d := &report.Directions[i]
		d.Advice = checkAdvice(*d, p.Name, add, r.Path)
	}
	return report, nil
}

// addCommand is the machine add that pairs name again, or "" when there is no
// command prefix for it here.
func addCommand(r *machine.Registry, name string) (string, error) {
	m, err := r.Lookup(name)
	if errors.Is(err, machine.ErrUnknownMachine) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return terminalText(fmt.Sprintf("recado machine add %s %s %s", m.Name, m.Kind, m.Target)), nil
}

// checkBack has p test the way from there to here over its command prefix.
func (a *app) checkBack(r *machine.Registry, p machine.Peer) (remote.CheckDirection, error) {
	d := remote.CheckDirection{From: p.Name, To: localMachine}
	listen, err := r.SelfListen()
	if err != nil {
		return d, err
	}
	if listen == "" {
		d.Result = checkNoListen
		return d, nil
	}
	self, err := r.SelfIDIfSet()
	if err != nil {
		return d, err
	}
	// Without an id, p can't have paired this machine.
	if self == "" {
		d.Address, d.Result = listen, checkNotPaired
		return d, nil
	}
	untested := func(why string) (remote.CheckDirection, error) {
		d.Address, d.Result, d.Error = listen, checkUntested, terminalText(why)
		d.Run = "recado machine check " + self
		return d, nil
	}
	command, err := prefixed(r, p.Name)
	if err != nil {
		return d, err
	}
	if !command {
		return untested("no command route to " + p.Name)
	}
	answer, err := remote.Client{Machines: r, CheckTimeout: a.checkTimeout}.Check(p.Name, self)
	if errors.Is(err, remote.ErrPeerTooOld) {
		return untested(fmt.Sprintf("the recado on %s is too old; update it there", p.Name))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		timeout := a.checkTimeout
		if timeout <= 0 {
			timeout = remote.CheckTimeout
		}
		return untested(fmt.Sprintf("no answer over the command route within %s", timeout))
	}
	if err != nil {
		return untested(err.Error())
	}
	if answer.ID != p.ID {
		return untested(fmt.Sprintf("the command for %s reaches a different machine", p.Name))
	}
	theirs := answer.Directions[0]
	switch theirs.Result {
	case checkOK, checkNoAnswer, checkRefused, checkKey, checkNotPaired, checkFailed:
	default:
		return untested(remote.ErrPeerAnswerUnknown.Error())
	}
	d.Result, d.Error = theirs.Result, terminalText(theirs.Error)
	// The address is the one pinned there, which is the one it connects to.
	// Without a pin there, it is where it would connect to.
	if d.Address = terminalText(theirs.Address); d.Address == "" {
		d.Address = listen
	}
	return d, nil
}

// checkAdvice is what to do about d, a direction between here and name. add
// pairs name again, when it can be done from here, and path is machines.toml.
func checkAdvice(d remote.CheckDirection, name, add, path string) string {
	receiver, there := name, "there"
	if d.To == localMachine {
		receiver, there = "this machine", "here"
	}
	_, port, _ := net.SplitHostPort(d.Address)
	switch d.Result {
	case checkNoAnswer:
		return fmt.Sprintf("something drops the connection: allow incoming TCP port %s on %s, in its firewall and in Tailscale's access rules", port, receiver)
	case checkRefused:
		return fmt.Sprintf("nothing listens on TCP port %s on %s; start an agent session %s, as recado listens only while one is live", port, receiver, there)
	case checkKey, checkNotPaired:
		if add == "" {
			return fmt.Sprintf("pair again: on %s, run recado machine add for this machine in a terminal", name)
		}
		return "pair again: run " + add + " in a terminal"
	case checkNoListen:
		return fmt.Sprintf("set listen under [self] in %s to this machine's IP address on the network the two machines share", path)
	case checkFailed:
		return fmt.Sprintf("check that %s is on and that TCP port %s there can be reached", receiver, port)
	}
	return ""
}

// writeCheck prints a line for each direction, and under it what to do when it
// failed or wasn't tested.
func writeCheck(w io.Writer, report remote.CheckReport) error {
	for _, d := range report.Directions {
		var status string
		switch d.Result {
		case checkOK:
			status = "ok"
		case checkNoAnswer:
			status = "no answer in time"
		case checkRefused:
			status = "connection refused"
		case checkKey:
			status = "key rejected or not the pinned one"
		case checkNotPaired:
			status = report.Name + " is not paired"
			if d.To == localMachine {
				status = report.Name + " has not paired this machine"
			}
		case checkNoListen:
			status = "this machine has no listen address"
		case checkUntested:
			status = "not tested: " + d.Error
		default:
			status = d.Error
		}
		address := ""
		if d.Address != "" {
			address = " (" + d.Address + ")"
		}
		if _, err := fmt.Fprintf(w, "%s -> %s%s: %s\n", d.From, d.To, address, status); err != nil {
			return err
		}
		next := d.Advice
		if d.Run != "" {
			next = fmt.Sprintf("to test it, run on %s: %s", report.Name, d.Run)
		}
		if next != "" {
			if _, err := fmt.Fprintf(w, "  %s\n", next); err != nil {
				return err
			}
		}
	}
	return nil
}
