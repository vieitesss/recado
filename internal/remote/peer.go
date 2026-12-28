package remote

import (
	"errors"

	"github.com/vieitesss/recado/internal/machine"
)

// PeerIdentity is what another recado answers about itself for pinning.
type PeerIdentity struct {
	ID          string `json:"id"`
	Listen      string `json:"listen"`
	Fingerprint string `json:"fingerprint"`
}

// PeerIdentity asks the recado on machineName for its self id, listen address
// and key fingerprint.
func (c Client) PeerIdentity(machineName string) (PeerIdentity, error) {
	cmd, err := c.command(machineName, "machine", "identify", "--json")
	if err != nil {
		return PeerIdentity{}, err
	}
	out, err := run(machineName, cmd, nil, false, nil)
	if err != nil {
		return PeerIdentity{}, err
	}
	var id PeerIdentity
	if err := decode(machineName, "machine identify", out, &id); err != nil {
		return PeerIdentity{}, err
	}
	if id.ID == "" || id.Fingerprint == "" {
		return PeerIdentity{}, InvalidResponse(machineName, "machine identify", errors.New("missing id or fingerprint"))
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
