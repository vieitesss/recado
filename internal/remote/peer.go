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

// PeerIdentity asks the recado on machineName for its self id, listen address
// and key fingerprint.
func (c Client) PeerIdentity(machineName string) (PeerIdentity, error) {
	timeout := c.IdentifyTimeout
	if timeout <= 0 {
		timeout = IdentifyTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd, err := c.commandContext(ctx, machineName, "machine", "identify", "--json")
	if err != nil {
		return PeerIdentity{}, err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := run(machineName, cmd, nil, false, nil)
	if err != nil {
		if ctx.Err() != nil {
			return PeerIdentity{}, fmt.Errorf("machine %q: identify timed out after %s: %w", machineName, timeout, ctx.Err())
		}
		if errors.Is(err, ErrRemoteUsage) {
			return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerTooOld, err)
		}
		return PeerIdentity{}, err
	}
	var id PeerIdentity
	if err := decode(machineName, "machine identify", out, &id); err != nil {
		if bytes.HasPrefix(out, mainIdentifyHelp) {
			return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerTooOld, err)
		}
		return PeerIdentity{}, fmt.Errorf("%w: %v", ErrPeerAnswerUnknown, err)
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
	timeout := c.CheckTimeout
	if timeout <= 0 {
		timeout = CheckTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd, err := c.commandContext(ctx, machineName, "machine", "check", "--asked", id, "--json")
	if err != nil {
		return CheckReport{}, err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := run(machineName, cmd, nil, false, nil)
	if err != nil {
		if ctx.Err() != nil {
			return CheckReport{}, fmt.Errorf("no answer over the command route within %s: %w", timeout, ctx.Err())
		}
		if errors.Is(err, ErrRemoteUsage) {
			return CheckReport{}, fmt.Errorf("%w: %v", ErrPeerTooOld, err)
		}
		return CheckReport{}, err
	}
	var report CheckReport
	if err := decode(machineName, "machine check", out, &report); err != nil || len(report.Directions) != 1 {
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
	timeout := c.UnpinTimeout
	if timeout <= 0 {
		timeout = UnpinTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd, err := c.commandContext(ctx, machineName, "machine", "unpin", "--asked", id, "--json")
	if err != nil {
		return err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := run(machineName, cmd, nil, false, nil)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("machine %q: unpin timed out after %s: %w", machineName, timeout, ctx.Err())
		}
		if errors.Is(err, ErrRemoteUsage) {
			return fmt.Errorf("%w: %v", ErrPeerTooOld, err)
		}
		return err
	}
	var answer UnpinAnswer
	if err := decode(machineName, "machine unpin", out, &answer); err != nil || !answer.Unpinned {
		if bytes.HasPrefix(out, mainIdentifyHelp) {
			return ErrPeerTooOld
		}
		return fmt.Errorf("%w: machine unpin", ErrPeerAnswerUnknown)
	}
	return nil
}
