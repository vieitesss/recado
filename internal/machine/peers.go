package machine

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/store"
)

// DefaultPeerPort is the port a Peer address or listener uses when none is
// written.
const DefaultPeerPort = 17236

// Peer is another machine that has exchanged keys with this one. Its key is
// the fingerprint of that machine's certificate public key.
type Peer struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Address string `json:"address"`
	Key     string `json:"key"`
}

var (
	ErrUnknownPeer = errors.New("unknown peer")
	ErrInvalidPeer = errors.New("invalid peer")
)

func validatePeerName(name string) error {
	if name == addr.LocalMachine {
		return fmt.Errorf("machine name %q is reserved", name)
	}
	if _, err := addr.Parse("recado://" + name + "/agent"); err != nil {
		return fmt.Errorf("invalid machine name %q", name)
	}
	return nil
}

// ValidatePeerName checks that name can name a Peer here.
func ValidatePeerName(name string) error { return validatePeerName(name) }

// PeerNameFromHostname returns the short hostname, lowercased and made a
// valid Peer name.
func PeerNameFromHostname(host string) (string, error) {
	if i := strings.IndexByte(host, '.'); i >= 0 {
		host = host[:i]
	}
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(host) {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if valid {
			b.WriteRune(r)
			dash = r == '-'
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	name := strings.TrimLeft(b.String(), "-._")
	name = strings.TrimRight(name, "-")
	if err := validatePeerName(name); err != nil {
		return "", fmt.Errorf("hostname %q does not make a valid name: %v", host, err)
	}
	return name, nil
}

func validatePeerID(id string) error {
	if _, err := addr.Parse("recado+upstream://" + id + "/agent"); err != nil {
		return fmt.Errorf("invalid peer id %q", id)
	}
	return nil
}

func validFingerprint(s string) bool {
	const prefix = "sha256:"
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	hex := s[len(prefix):]
	if len(hex) != 64 {
		return false
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validatePeer(p Peer) error {
	if err := validatePeerName(p.Name); err != nil {
		return err
	}
	if p.ID == "" {
		return fmt.Errorf("peer %q has no id", p.Name)
	}
	if err := validatePeerID(p.ID); err != nil {
		return err
	}
	if p.Address == "" {
		return fmt.Errorf("peer %q has no address", p.Name)
	}
	if _, err := normalizePeerAddress(p.Address); err != nil {
		return err
	}
	if p.Key == "" {
		return fmt.Errorf("peer %q has no key", p.Name)
	}
	if !validFingerprint(p.Key) {
		return fmt.Errorf("invalid peer key fingerprint %q for peer %q", p.Key, p.Name)
	}
	return nil
}

// ValidatePeer checks p as the registry does for a Peer and returns p with its
// address normalized. It reads and writes no registry.
func ValidatePeer(p Peer) (Peer, error) {
	if len(p.Name) > maxNameLen {
		return Peer{}, fmt.Errorf("%w: machine name too long (%d bytes; at most %d fit its relay state files)", ErrInvalidPeer, len(p.Name), maxNameLen)
	}
	norm, err := normalizePeerAddress(p.Address)
	if err != nil {
		return Peer{}, fmt.Errorf("%w: %v", ErrInvalidPeer, err)
	}
	p.Address = norm
	if err := validatePeer(p); err != nil {
		return Peer{}, fmt.Errorf("%w: %v", ErrInvalidPeer, err)
	}
	return p, nil
}

func normalizePort(port string) (string, error) {
	if port == "" {
		return "", fmt.Errorf("empty port")
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return "", fmt.Errorf("invalid port %q", port)
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid port %q", port)
	}
	return strconv.Itoa(n), nil
}

func splitHostPort(s string) (host, port string, hasPort bool, err error) {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := s[1 : len(s)-1]
		if _, err := netip.ParseAddr(inner); err != nil {
			return "", "", false, fmt.Errorf("invalid address %q", s)
		}
		return inner, "", false, nil
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.String(), "", false, nil
	}
	if strings.Contains(s, ":") {
		host, port, err = net.SplitHostPort(s)
		if err != nil {
			return "", "", false, fmt.Errorf("invalid address %q", s)
		}
		return host, port, true, nil
	}
	return s, "", false, nil
}

func invalidAddressChars(s string) bool {
	return strings.IndexFunc(s, unicode.IsSpace) >= 0 || strings.IndexFunc(s, unicode.IsControl) >= 0
}

func normalizePeerAddress(s string) (string, error) {
	if s == "" || invalidAddressChars(s) {
		return "", fmt.Errorf("invalid peer address %q", s)
	}
	host, port, hasPort, err := splitHostPort(s)
	if err != nil {
		return "", fmt.Errorf("invalid peer address %q", s)
	}
	if host == "" || strings.HasPrefix(host, "-") {
		return "", fmt.Errorf("invalid peer address %q", s)
	}
	if hasPort {
		if port, err = normalizePort(port); err != nil {
			return "", fmt.Errorf("invalid peer address %q: %v", s, err)
		}
	} else {
		port = strconv.Itoa(DefaultPeerPort)
	}
	return net.JoinHostPort(host, port), nil
}

func normalizeListen(s string) (string, error) {
	const want = "IP or IP:PORT"
	if s == "" {
		return "", fmt.Errorf("invalid listen address %q: wildcard address is not allowed", s)
	}
	if invalidAddressChars(s) {
		return "", fmt.Errorf("invalid listen address %q: want %s", s, want)
	}
	host, port := s, strconv.Itoa(DefaultPeerPort)
	if a, err := netip.ParseAddr(s); err == nil {
		host = a.String()
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		host = s[1 : len(s)-1]
	} else {
		if !strings.Contains(s, ":") {
			return "", fmt.Errorf("invalid listen address %q: want %s", s, want)
		}
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			return "", fmt.Errorf("invalid listen address %q: want %s", s, want)
		}
		host = h
		if port, err = normalizePort(p); err != nil {
			return "", fmt.Errorf("invalid listen address %q: %v", s, err)
		}
	}
	if host == "" {
		return "", fmt.Errorf("invalid listen address %q: wildcard address is not allowed", s)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("invalid listen address %q: want %s", s, want)
	}
	if ip.WithZone("").Unmap().IsUnspecified() {
		return "", fmt.Errorf("invalid listen address %q: wildcard address is not allowed", s)
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// ListPeers reads the [peers.NAME] tables, sorted by name.
func (r *Registry) ListPeers() ([]Peer, error) {
	c, err := r.read()
	if err != nil {
		return nil, err
	}
	peers := append([]Peer{}, c.peers...)
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	return peers, nil
}

// LookupPeer returns the Peer named name.
func (r *Registry) LookupPeer(name string) (Peer, error) {
	peers, err := r.ListPeers()
	if err != nil {
		return Peer{}, err
	}
	names := make([]string, 0, len(peers))
	for _, p := range peers {
		if p.Name == name {
			return p, nil
		}
		names = append(names, p.Name)
	}
	list := strings.Join(names, ", ")
	if list == "" {
		list = "none configured"
	}
	return Peer{}, fmt.Errorf("%w %q (configured: %s)", ErrUnknownPeer, name, list)
}

// LookupPeerByID returns the Peer whose installation id is id.
func (r *Registry) LookupPeerByID(id string) (Peer, error) {
	peers, err := r.ListPeers()
	if err != nil {
		return Peer{}, err
	}
	ids := make([]string, 0, len(peers))
	for _, p := range peers {
		if p.ID == id {
			return p, nil
		}
		ids = append(ids, p.ID)
	}
	list := strings.Join(ids, ", ")
	if list == "" {
		list = "none configured"
	}
	return Peer{}, fmt.Errorf("%w with id %q (configured: %s)", ErrUnknownPeer, id, list)
}

func checkPeerConflicts(c contents, p Peer, replacing bool) error {
	if c.selfID != "" {
		if p.Name == c.selfID {
			return fmt.Errorf("peer name %q is this machine's [self] id", p.Name)
		}
		if p.ID == c.selfID {
			return fmt.Errorf("peer id %q is this machine's [self] id", p.ID)
		}
	}
	for _, m := range c.machines {
		if m.Name == p.ID && m.Name != p.Name {
			return fmt.Errorf("peer id %q equals the machine name %q", p.ID, m.Name)
		}
	}
	for _, q := range c.peers {
		if replacing && q.Name == p.Name {
			continue
		}
		if q.Name == p.Name {
			return fmt.Errorf("peer %q already exists", p.Name)
		}
		if q.ID == p.ID {
			return fmt.Errorf("peer id %q is already used by peer %q", p.ID, q.Name)
		}
		if q.ID == p.Name {
			return fmt.Errorf("peer name %q equals the id of peer %q", p.Name, q.Name)
		}
		if q.Name == p.ID {
			return fmt.Errorf("peer id %q equals the name of peer %q", p.ID, q.Name)
		}
	}
	return nil
}

// SetPeer adds a Peer, replacing the one with the same name. It normalizes the
// address to include the port.
func (r *Registry) SetPeer(p Peer) error {
	return r.putPeer(p, false)
}

// PinPeer adds a Peer, replacing one with the same name and id, but refuses a
// name that already belongs to a different machine.
func (r *Registry) PinPeer(p Peer) error {
	return r.putPeer(p, true)
}

// CheckPeerConflicts reports whether this registry would refuse p as a Peer
// because of an existing entry, as SetPeer would. It writes nothing.
func (r *Registry) CheckPeerConflicts(p Peer) error {
	c, err := r.read()
	if err != nil {
		return err
	}
	if err := checkPeerConflicts(c, p, true); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPeer, err)
	}
	return nil
}

func (r *Registry) putPeer(p Peer, refuseOtherOwner bool) error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer store.Unlock(lock)
	p, err = ValidatePeer(p)
	if err != nil {
		return err
	}
	c, err := r.read()
	if err != nil {
		return err
	}
	if refuseOtherOwner {
		for _, q := range c.peers {
			if q.Name == p.Name && q.ID != p.ID {
				return fmt.Errorf("%w: peer name %q already belongs to machine %q", ErrInvalidPeer, p.Name, q.ID)
			}
		}
	}
	if err := checkPeerConflicts(c, p, true); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPeer, err)
	}
	raw, err := os.ReadFile(r.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	nl := lineEnding(raw)
	data, err := removeTables(raw, p.Name, "peers")
	if err != nil {
		return err
	}
	if data, err = removeUpstreams(data, c, p.Name, p.ID); err != nil {
		return err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, nl...)
	}
	key := tableKey(p.Name)
	data = append(data, fmt.Appendf(nil, "%s[peers.%s]%sid = %s%saddress = %s%skey = %s%s",
		nl, key, nl, strconv.Quote(p.ID), nl, strconv.Quote(p.Address), nl, strconv.Quote(p.Key), nl)...)
	return r.write(data)
}

// RemovePeer removes the [peers.NAME] table, leaving a [machines.NAME] table
// with the same name alone.
func (r *Registry) RemovePeer(name string) error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer store.Unlock(lock)
	c, err := r.read()
	if err != nil {
		return err
	}
	found := false
	names := make([]string, 0, len(c.peers))
	for _, p := range c.peers {
		if p.Name == name {
			found = true
		}
		names = append(names, p.Name)
	}
	if !found {
		sort.Strings(names)
		list := strings.Join(names, ", ")
		if list == "" {
			list = "none configured"
		}
		return fmt.Errorf("%w %q (configured: %s)", ErrUnknownPeer, name, list)
	}
	raw, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	data, err := removeTables(raw, name, "peers")
	if err != nil {
		return err
	}
	return r.write(data)
}
