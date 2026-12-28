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
