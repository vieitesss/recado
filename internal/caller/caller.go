// Package caller resolves which Agent an invocation is and the address other
// machines use to reply to it.
package caller

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// ErrNotLocalAgent reports that an address names an Agent that is not an agent
// on this machine, so it has no upstream address here.
var ErrNotLocalAgent = errors.New("not an agent on this machine")

// Resolver resolves the caller from an environment and state directory.
type Resolver struct {
	Harnesses harness.Set
	Env       []string
	Root      string
	Machines  *machine.Registry
}

// Current returns a Resolver for this process.
func Current() Resolver {
	return Resolver{Harnesses: harness.Default(), Env: os.Environ()}
}

// Whoami returns the Address the invocation runs as.
func (r Resolver) Whoami() (addr.Address, error) {
	return harness.Identity{Harnesses: r.Harnesses, Env: r.Env, KnownAgent: r.knownAgent}.Whoami()
}

// Upstream returns self's address on this installation's permanent id, which
// is how agents on other machines reply to it.
func (r Resolver) Upstream(self addr.Address) (addr.Address, error) {
	if !self.IsLocal() {
		return addr.Address{}, fmt.Errorf("%s is %w", self, ErrNotLocalAgent)
	}
	machines, err := r.machineRegistry()
	if err != nil {
		return addr.Address{}, err
	}
	id, err := machines.SelfID()
	if err != nil {
		return addr.Address{}, fmt.Errorf("installation id: %w", err)
	}
	return addr.Address{Machine: id, Agent: self.Agent, Upstream: true}, nil
}

func (r Resolver) knownAgent(id string) bool {
	root, err := r.root()
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(root, "agents")); err != nil {
		return false
	}
	_, err = store.At(root).Lookup(id)
	return err == nil
}

func (r Resolver) root() (string, error) {
	if r.Root != "" {
		return r.Root, nil
	}
	return store.DefaultRootFromEnv(func(name string) string {
		v, _ := lookupEnv(r.Env, name)
		return v
	})
}

func (r Resolver) machineRegistry() (*machine.Registry, error) {
	if r.Machines != nil {
		return r.Machines, nil
	}
	if r.Env == nil {
		return machine.Default()
	}
	base, _ := lookupEnv(r.Env, "XDG_CONFIG_HOME")
	if base == "" {
		home, _ := lookupEnv(r.Env, "HOME")
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return nil, err
			}
		}
		base = filepath.Join(home, ".config")
	}
	return &machine.Registry{
		Path:  filepath.Join(base, "recado", "machines.toml"),
		Kinds: machine.DefaultKinds(),
	}, nil
}

func lookupEnv(env []string, name string) (string, bool) {
	prefix := name + "="
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, prefix); ok {
			return v, v != ""
		}
	}
	return "", false
}
