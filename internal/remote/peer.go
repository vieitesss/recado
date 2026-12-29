package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vieitesss/recado/internal/machine"
)

// IdentifyTimeout bounds how long asking another recado for its identity waits.
const IdentifyTimeout = 15 * time.Second

// UnpinTimeout bounds how long asking another recado to unpin waits.
const UnpinTimeout = 30 * time.Second

// ErrPeerTooOld means the recado on the machine rejected the identify command
// as usage or printed the help an older recado gives for it.
var ErrPeerTooOld = errors.New("recado on the machine is too old to answer")

// ErrPeerAnswerUnknown means the machine's answer to identify was not an
// identity, as when a login shell prints text before the command runs.
var ErrPeerAnswerUnknown = errors.New("the machine's answer wasn't understood; a shell that prints text at login can cause this")

// mainIdentifyHelp is what recado built from main prints for the unknown
// machine identify command.
var mainIdentifyHelp = []byte("Manage remote machines\n\nUsage:\n  recado machine [command]\n")

// PeerIdentity is what another recado answers about itself for pinning.
type PeerIdentity struct {
	ID          string         `json:"id"`
	Listen      string         `json:"listen"`
	Fingerprint string         `json:"fingerprint"`
	Pinned      []machine.Peer `json:"pinned,omitempty"`
}

// ask runs the machine subcommand args on machineName's recado, waiting timeout,
// or fallback when that is unset, and decodes its answer into v. late words the
// error for no answer in time, before the time waited. An answer that can't be
// decoded is in out, with the reason in undecoded.
func (c Client) ask(machineName string, timeout, fallback time.Duration, late string, v any, args ...string) (out []byte, undecoded, err error) {
	if timeout <= 0 {
		timeout = fallback
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd, err := c.commandContext(ctx, machineName, args...)
	if err != nil {
		return nil, nil, err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	out, err = run(machineName, cmd, nil, false, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("%s %s: %w", late, timeout, ctx.Err())
		}
		if errors.Is(err, ErrRemoteUsage) {
			return nil, nil, fmt.Errorf("%w: %v", ErrPeerTooOld, err)
		}
		return nil, nil, err
	}
	return out, decode(machineName, args[0]+" "+args[1], out, v), nil
}

// PeerIdentity asks the recado on machineName for its self id, listen address
// and key fingerprint.
func (c Client) PeerIdentity(machineName string) (PeerIdentity, error) {
	var id PeerIdentity
	out, undecoded, err := c.ask(machineName, c.IdentifyTimeout, IdentifyTimeout,
		fmt.Sprintf("machine %q: identify timed out after", machineName), &id,
		"machine", "identify", "--json")
	if err != nil {
		return PeerIdentity{}, err
	}
	if undecoded != nil {
		if bytes.HasPrefix(out, mainIdentifyHelp) {
			return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerTooOld, undecoded)
		}
		return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerAnswerUnknown, undecoded)
	}
	if id.Listen == "" {
		return id, nil
	}
	if id.ID == "" || id.Fingerprint == "" {
		return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerAnswerUnknown, InvalidResponse(machineName, "machine identify", errors.New("missing id or fingerprint")))
	}
	return id, nil
}

// PinPeer writes p as a Peer on machineName.
func (c Client) PinPeer(machineName string, p machine.Peer) error {
	cmd, err := c.command(machineName, "machine", "pin",
		"--name", p.Name, "--id", p.ID, "--address", p.Address, "--key", p.Key)
	if err != nil {
		return err
	}
	_, err = run(machineName, cmd, nil, false, nil)
	return err
}

// CheckTimeout bounds how long asking another recado to check this machine
// waits.
const CheckTimeout = 20 * time.Second

// CheckDirection is what testing one direction between two Peers came to.
type CheckDirection struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Address string `json:"address,omitempty"`
	Result  string `json:"result"`
	Error   string `json:"error,omitempty"`
	Advice  string `json:"advice,omitempty"`
	// Run is the command that tests an untested direction on the other machine.
	Run string `json:"run,omitempty"`
}

// CheckReport is what machine check prints. ID is the answering machine's, set
// when another machine asked.
type CheckReport struct {
	Name       string           `json:"name"`
	ID         string           `json:"id,omitempty"`
	Directions []CheckDirection `json:"directions"`
}

// Check asks the recado on machineName to test the way from there to the
// machine with the permanent id.
func (c Client) Check(machineName, id string) (CheckReport, error) {
	var report CheckReport
	out, undecoded, err := c.ask(machineName, c.CheckTimeout, CheckTimeout,
		"no answer over the command route within", &report,
		"machine", "check", "--asked", id, "--json")
	if err != nil {
		return CheckReport{}, err
	}
	if undecoded != nil || len(report.Directions) != 1 {
		if bytes.HasPrefix(out, mainIdentifyHelp) {
			return CheckReport{}, ErrPeerTooOld
		}
		return CheckReport{}, ErrPeerAnswerUnknown
	}
	return report, nil
}

// UnpinAnswer is what another recado answers when asked to unpin.
type UnpinAnswer struct {
	Name     string `json:"name"`
	Unpinned bool   `json:"unpinned"`
}

// Unpin asks the recado on machineName to unpin the machine with the permanent
// id, moving what it holds for it to the way it reached it before. It succeeds
// when that machine has no such Peer.
func (c Client) Unpin(machineName, id string) error {
	var answer UnpinAnswer
	out, undecoded, err := c.ask(machineName, c.UnpinTimeout, UnpinTimeout,
		fmt.Sprintf("machine %q: unpin timed out after", machineName), &answer,
		"machine", "unpin", "--asked", id, "--json")
	if err != nil {
		return err
	}
	if undecoded != nil || !answer.Unpinned {
		if bytes.HasPrefix(out, mainIdentifyHelp) {
			return ErrPeerTooOld
		}
		return fmt.Errorf("%w: machine unpin", ErrPeerAnswerUnknown)
	}
	return nil
}
