package machine

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/vieitesss/recado/internal/store"
)

// Upstream is the name a machine without a command prefix was pinned under,
// kept after unpinning so that addresses agents hold go on working.
type Upstream struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// ListUpstreams reads the [upstreams.NAME] tables whose name no machine or Peer
// has, sorted by name.
func (r *Registry) ListUpstreams() ([]Upstream, error) {
	c, err := r.read()
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, m := range c.machines {
		taken[m.Name] = true
	}
	for _, p := range c.peers {
		taken[p.Name] = true
	}
	var out []Upstream
	for _, u := range c.upstreams {
		if !taken[u.Name] {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b Upstream) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// LookupUpstream returns the Upstream named name. A machine or Peer of that name
// wins over it.
func (r *Registry) LookupUpstream(name string) (Upstream, error) {
	upstreams, err := r.ListUpstreams()
	if err != nil {
		return Upstream{}, err
	}
	for _, u := range upstreams {
		if u.Name == name {
			return u, nil
		}
	}
	return Upstream{}, fmt.Errorf("%w %q", ErrUnknownPeer, name)
}

// Unpin removes the [peers.NAME] table. Without a [machines.NAME] table it keeps
// the name and id as [upstreams.NAME], in the same write.
func (r *Registry) Unpin(name string) error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer store.Unlock(lock)
	c, err := r.read()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(c.peers, func(p Peer) bool { return p.Name == name })
	if i < 0 {
		return fmt.Errorf("%w %q", ErrUnknownPeer, name)
	}
	p := c.peers[i]
	data, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	if data, err = removeTables(data, name, "peers"); err != nil {
		return err
	}
	if data, err = removeUpstreams(data, c, p.Name, p.ID); err != nil {
		return err
	}
	if !slices.ContainsFunc(c.machines, func(m Machine) bool { return m.Name == name }) {
		nl := lineEnding(data)
		if len(data) > 0 && data[len(data)-1] != '\n' {
			data = append(data, nl...)
		}
		data = append(data, fmt.Appendf(nil, "%s[upstreams.%s]%sid = %s%s", nl, tableKey(name), nl, strconv.Quote(p.ID), nl)...)
	}
	return r.write(data)
}

// removeUpstreams removes the Upstream tables named name or holding id.
func removeUpstreams(data []byte, c contents, name, id string) ([]byte, error) {
	var err error
	for _, u := range c.upstreams {
		if u.Name == name || u.ID == id {
			if data, err = removeTables(data, u.Name, "upstreams"); err != nil {
				return nil, err
			}
		}
	}
	return data, nil
}

func tableKey(name string) string {
	if strings.Contains(name, ".") {
		return strconv.Quote(name)
	}
	return name
}

func validateUpstream(u Upstream) error {
	if err := validatePeerName(u.Name); err != nil {
		return err
	}
	if u.ID == "" {
		return errors.New("upstream " + strconv.Quote(u.Name) + " has no id")
	}
	return validatePeerID(u.ID)
}
