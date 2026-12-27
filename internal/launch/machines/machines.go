// Package machines selects launch Hosts from recado's machine registry.
package machines

import "github.com/vieitesss/recado/internal/machine"

// Host describes one [machines.<name>] entry in machines.toml.
type Host = machine.Machine

// SSHHosts returns every configured ssh host with a non-empty target in file order.
func SSHHosts() ([]Host, error) {
	allHosts, err := Load()
	if err != nil {
		return nil, err
	}
	var sshHosts []Host
	for _, h := range allHosts {
		if h.Kind == "ssh" && h.Target != "" {
			sshHosts = append(sshHosts, h)
		}
	}
	return sshHosts, nil
}

// Load reads [machines.<name>] entries from recado's machines.toml in file order.
// A missing file returns an empty slice and nil error.
func Load() ([]Host, error) {
	registry, err := machine.Default()
	if err != nil {
		return nil, err
	}
	return registry.Entries()
}

// Find returns the Host entry matching name, regardless of whether kind/target are set.
func Find(hosts []Host, name string) (Host, bool) {
	for _, h := range hosts {
		if h.Name == name {
			return h, true
		}
	}
	return Host{}, false
}
