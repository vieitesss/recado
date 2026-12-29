package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/tui"
)

func ensureMachine(r *machine.Registry, name, kind, target string) error {
	existing, err := r.Lookup(name)
	if err == nil {
		if existing.Kind == kind && existing.Target == target {
			return nil
		}
		return r.Add(name, kind, target)
	}
	if !errors.Is(err, machine.ErrUnknownMachine) {
		return err
	}
	if err := r.Add(name, kind, target); err != nil {
		if existing, lerr := r.Lookup(name); lerr == nil && existing.Kind == kind && existing.Target == target {
			return nil
		}
		return err
	}
	return nil
}

func (a *app) stdinIsTerminal(r io.Reader) bool {
	if a.stdinTerminal != nil {
		return a.stdinTerminal(r)
	}
	f, ok := r.(*os.File)
	return ok && tui.IsTerminal(f)
}

func (a *app) currentHostname() (string, error) {
	if a.hostname != nil {
		return a.hostname()
	}
	return os.Hostname()
}

func (a *app) localPeerName(as string) (string, error) {
	if as != "" {
		if err := machine.ValidatePeerName(as); err != nil {
			return "", usagef("--as: %v", err)
		}
		return as, nil
	}
	host, err := a.currentHostname()
	if err != nil {
		return "", fmt.Errorf("cannot name this machine there: %v; pass --as NAME", err)
	}
	name, err := machine.PeerNameFromHostname(host)
	if err != nil {
		return "", fmt.Errorf("%v; pass --as NAME", err)
	}
	return name, nil
}

func peerTableHeader(name string) string {
	if strings.Contains(name, ".") {
		return fmt.Sprintf("[peers.%s]", strconv.Quote(name))
	}
	return "[peers." + name + "]"
}

// terminalText makes text from elsewhere safe to print on a terminal.
func terminalText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

type sanitizedError struct{ err error }

func (e sanitizedError) Error() string { return terminalText(e.err.Error()) }
func (e sanitizedError) Unwrap() error { return e.err }

func notPeer(w io.Writer, name, reason string) error {
	reason = strings.Join(strings.Fields(terminalText(reason)), " ")
	_, err := fmt.Fprintf(w, "machine %q is not a Peer: %s\n", name, reason)
	return err
}

// identityText is how a machine is described, so that what identify prints can
// be compared with what add prints.
func identityText(id, address, fingerprint string) string {
	return fmt.Sprintf("id %s, address %s, fingerprint %s", id, address, fingerprint)
}

func peerLine(label, id, address, fingerprint, pinnedKey string) string {
	line := fmt.Sprintf("machine %s: %s", label, identityText(id, address, fingerprint))
	if pinnedKey != "" && pinnedKey != fingerprint {
		line += fmt.Sprintf(" (differs from pinned %s)", pinnedKey)
	}
	return line
}

func writePeerSummary(w io.Writer, name string, remoteID remote.PeerIdentity, pinnedKey, remoteName, localID, localListen, localFP, localPinnedKey string) {
	fmt.Fprintln(w, peerLine(name, remoteID.ID, remoteID.Listen, remoteID.Fingerprint, pinnedKey))
	fmt.Fprintln(w, peerLine(remoteName, localID, localListen, localFP, localPinnedKey))
}

func pinnedForID(identity remote.PeerIdentity, id string) *machine.Peer {
	for i := range identity.Pinned {
		if identity.Pinned[i].ID == id {
			p, err := machine.ValidatePeer(identity.Pinned[i])
			if err != nil {
				return nil
			}
			return &p
		}
	}
	return nil
}

func undoPeerAdvice(remoteName, name string, previous *machine.Peer) string {
	if previous != nil {
		return fmt.Sprintf("to undo, restore %s on machine %q to address %q and key %q in machines.toml",
			peerTableHeader(remoteName), name, previous.Address, previous.Key)
	}
	return fmt.Sprintf("to undo, remove that table from machines.toml on machine %q", name)
}

func (a *app) tryPinMachine(cmd *cobra.Command, r *machine.Registry, name, kind, target, as string) (pinned bool, err error) {
	errW := cmd.ErrOrStderr()
	localListen, err := r.SelfListen()
	if err != nil {
		return false, err
	}
	if localListen == "" {
		return false, notPeer(errW, name, "this machine has no [self] listen address")
	}
	client := remote.Client{Machines: r, IdentifyTimeout: a.peerTimeout}
	remoteID, err := client.PeerIdentity(name)
	if err != nil {
		if errors.Is(err, remote.ErrPeerTooOld) {
			return false, notPeer(errW, name, fmt.Sprintf("the recado on machine %q is too old to answer; update it there", name))
		}
		return false, notPeer(errW, name, err.Error())
	}
	if remoteID.Listen == "" {
		return false, notPeer(errW, name, fmt.Sprintf("machine %q has no [self] listen address", name))
	}
	candidate, err := machine.ValidatePeer(machine.Peer{
		Name: name, ID: remoteID.ID, Address: remoteID.Listen, Key: remoteID.Fingerprint,
	})
	if err != nil {
		return false, notPeer(errW, name, err.Error())
	}
	if err := r.CheckPeerConflicts(candidate); err != nil {
		return false, err
	}
	remoteID.Listen = candidate.Address
	terminal := a.stdinIsTerminal(cmd.InOrStdin())
	remoteName, nameErr := a.localPeerName(as)
	if nameErr != nil && terminal {
		return false, nameErr
	}
	if nameErr != nil {
		replay := fmt.Sprintf("recado machine add --as NAME %s %s %s", name, kind, target)
		_, err := fmt.Fprintf(errW, "not pinned: stdin is not a terminal; run %q in a terminal to pin\n", replay)
		return false, err
	}
	localID, err := r.SelfID()
	if err != nil {
		return false, err
	}
	localKey, err := peer.Load(r.Path)
	if err != nil {
		return false, err
	}
	localFP := localKey.Fingerprint()
	existing, lerr := r.LookupPeer(name)
	if lerr != nil && !errors.Is(lerr, machine.ErrUnknownPeer) {
		return false, lerr
	}
	pinnedKey := ""
	if lerr == nil {
		pinnedKey = existing.Key
	}
	previous := pinnedForID(remoteID, localID)
	localPinnedKey := ""
	if previous != nil {
		localPinnedKey = previous.Key
	}
	writePeerSummary(errW, name, remoteID, pinnedKey, remoteName, localID, localListen, localFP, localPinnedKey)
	if !terminal {
		replay := fmt.Sprintf("recado machine add %s %s %s", name, kind, target)
		if as != "" {
			replay = fmt.Sprintf("recado machine add --as %s %s %s %s", as, name, kind, target)
		}
		_, err := fmt.Fprintf(errW, "not pinned: stdin is not a terminal; run %q in a terminal to pin\n", replay)
		return false, err
	}
	if _, err := fmt.Fprintf(errW, "Pin machine %q and machine %q as Peers? y/N ", name, remoteName); err != nil {
		return false, err
	}
	line, readErr := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if readErr != nil || (answer != "y" && answer != "yes") {
		_, err := fmt.Fprintln(errW, "not pinned")
		return false, err
	}
	if err := client.PinPeer(name, machine.Peer{Name: remoteName, ID: localID, Address: localListen, Key: localFP}); err != nil {
		return false, sanitizedError{err}
	}
	if err := r.SetPeer(candidate); err != nil {
		return false, fmt.Errorf("wrote %s on machine %q with id %q, address %q, key %q, but pinning machine %q here failed: %w; %s",
			peerTableHeader(remoteName), name, localID, localListen, localFP, name, err, undoPeerAdvice(remoteName, name, previous))
	}
	return true, nil
}

func (a *app) newMachineIdentifyCmd() *cobra.Command {
	return &cobra.Command{
		Use: "identify", Short: "Show this machine's id, listen address and fingerprint", Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			listen, err := r.SelfListen()
			if err != nil {
				return err
			}
			if listen == "" {
				if jsonFlag(cmd) {
					return printJSON(cmd.OutOrStdout(), remote.PeerIdentity{})
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "this machine has no [self] listen address; set listen under [self] in %s to this machine's IP address on the network the two machines share\n", r.Path)
				return err
			}
			id, err := r.SelfID()
			if err != nil {
				return err
			}
			key, err := peer.Load(r.Path)
			if err != nil {
				return err
			}
			if !jsonFlag(cmd) {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "this machine: %s\n", identityText(id, listen, key.Fingerprint()))
				return err
			}
			pinned, err := r.ListPeers()
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), remote.PeerIdentity{
				ID: id, Listen: listen, Fingerprint: key.Fingerprint(), Pinned: pinned,
			})
		}),
	}
}

func (a *app) newMachinePinCmd() *cobra.Command {
	var p machine.Peer
	cmd := &cobra.Command{
		Use: "pin", Hidden: true, Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			r, err := a.machineRegistry()
			if err != nil {
				return err
			}
			return r.PinPeer(p)
		}),
	}
	cmd.Flags().StringVar(&p.Name, "name", "", "name for the peer on this machine")
	cmd.Flags().StringVar(&p.ID, "id", "", "peer's self id")
	cmd.Flags().StringVar(&p.Address, "address", "", "peer's listen address")
	cmd.Flags().StringVar(&p.Key, "key", "", "peer's fingerprint")
	return cmd
}
