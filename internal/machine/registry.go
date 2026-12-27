// Package machine manages the configured transports to other machines.
package machine

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/store"
)

var (
	ErrUnknownMachine = errors.New("unknown machine")
	ErrInvalidMachine = errors.New("invalid machine")
)

type Machine struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

// Kind turns a target into the command prefix used to run a command there.
type Kind func(target string) []string

// SSHOptions are the non-interactive ssh options used for every connection
// recado makes: no prompts, and bounded connect and dead-peer detection.
func SSHOptions() []string {
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
}

func DefaultKinds() map[string]Kind {
	return map[string]Kind{
		"ssh": func(t string) []string {
			return append(append([]string{"ssh"}, SSHOptions()...), t)
		},
		"docker": func(t string) []string { return []string{"docker", "exec", "-i", t} },
		"podman": func(t string) []string { return []string{"podman", "exec", "-i", t} },
	}
}

type Registry struct {
	Path  string
	Kinds map[string]Kind
}

func defaultPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "recado", "machines.toml"), nil
}

// Default is the registry of the machines this user configured, in
// recado/machines.toml under XDG_CONFIG_HOME or ~/.config.
func Default() (*Registry, error) {
	path, err := defaultPath()
	if err != nil {
		return nil, err
	}
	return &Registry{Path: path, Kinds: DefaultKinds()}, nil
}

// maxNameLen leaves room for a machine's longest relay state file name suffix
// within the 255-byte file name limit. The relay uses the name as given.
const maxNameLen = 255 - len(".undeliverable-state")

func (r *Registry) validate(m Machine) error {
	if m.Name == addr.LocalMachine {
		return fmt.Errorf("machine name %q is reserved", m.Name)
	}
	if _, err := addr.Parse("recado://" + m.Name + "/agent"); err != nil {
		return fmt.Errorf("invalid machine name %q", m.Name)
	}
	if _, ok := r.Kinds[m.Kind]; !ok {
		return fmt.Errorf("unknown machine kind %q", m.Kind)
	}
	if m.Target == "" || strings.HasPrefix(m.Target, "-") || strings.IndexFunc(m.Target, unicode.IsSpace) >= 0 || strings.IndexFunc(m.Target, unicode.IsControl) >= 0 {
		return fmt.Errorf("invalid machine target %q", m.Target)
	}
	return nil
}

// contents is what recado reads from machines.toml.
type contents struct {
	machines []Machine
	// settings are the keys set directly under [machines], whose names Add
	// cannot use for a table.
	settings map[string]bool
	selfID   string // [self] id, empty when there is none
	hasSelf  bool   // the file defines self, with or without an id
}

// List reads the [machines.NAME] tables with their quoted kind and target,
// sorted by name. It ignores other tables and keys, which a newer recado may
// have written, but refuses a [self] id that is not usable.
func (r *Registry) List() ([]Machine, error) {
	machines, err := r.ListInFileOrder()
	if err != nil {
		return nil, err
	}
	sort.Slice(machines, func(i, j int) bool { return machines[i].Name < machines[j].Name })
	return machines, nil
}

// ListInFileOrder reads the [machines.NAME] tables in the order they appear in
// the file.
func (r *Registry) ListInFileOrder() ([]Machine, error) {
	c, err := r.read()
	return c.machines, err
}

func (r *Registry) read() (contents, error) {
	data, err := os.ReadFile(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		return contents{machines: []Machine{}}, nil
	}
	if err != nil {
		return contents{}, err
	}
	var machines []Machine
	var selfID string
	inSelf, hasSelf := false, false
	seen := map[string]bool{}
	keys := map[string]bool{}
	settings := map[string]bool{}
	line := 0
	fail := func(err error) (contents, error) {
		return contents{}, fmt.Errorf("%s:%d: %w", r.Path, line, err)
	}
	finish := func() error {
		if len(machines) == 0 {
			return nil
		}
		return r.validate(machines[len(machines)-1])
	}
	stmts, err := statements(string(data))
	if err != nil {
		line = stmts[len(stmts)-1].line
		return fail(err)
	}
	top, inMachines, inMachine := true, false, false
	for _, st := range stmts {
		line = st.line
		s := st.trimmed()
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "[") {
			if err := finish(); err != nil {
				return fail(err)
			}
			path, array, err := header(s)
			if err != nil {
				return fail(err)
			}
			top = false
			inMachines = len(path) == 1 && path[0] == "machines"
			inMachine = len(path) == 2 && path[0] == "machines"
			if array && (inMachines || inMachine) {
				return fail(fmt.Errorf("invalid table %q", s))
			}
			inSelf = len(path) == 1 && path[0] == "self"
			if inSelf {
				if array || hasSelf {
					return fail(fmt.Errorf("invalid or duplicate table %q", s))
				}
				hasSelf = true
			}
			if !inMachine {
				continue
			}
			name := path[1]
			if seen[name] {
				return fail(fmt.Errorf("duplicate machine %q", name))
			}
			seen[name] = true
			machines = append(machines, Machine{Name: name})
			keys = map[string]bool{}
			continue
		}
		path, value, err := cutKey(s)
		if err != nil || !strings.HasPrefix(value, "=") {
			return fail(fmt.Errorf("invalid line %q", s))
		}
		key := path[0]
		// A machine written as a key would be lost if ignored: machines at the
		// top level, or under [machines] an inline machine or a dotted kind or target.
		last := path[len(path)-1]
		value = strings.TrimSpace(value[1:])
		definesMachine := inMachines && (len(path) > 1 && (last == "kind" || last == "target") ||
			strings.HasPrefix(value, "{") && inlineTableHas(value, "kind", "target"))
		if top && key == "machines" || definesMachine {
			return fail(fmt.Errorf("invalid key %q: write a [machines.NAME] table", key))
		}
		if top && key == "self" {
			hasSelf = true
		}
		if inMachines {
			settings[key] = true
		}
		if inSelf && key == "id" {
			if len(path) > 1 || selfID != "" {
				return fail(fmt.Errorf("invalid or duplicate key %q", key))
			}
			if selfID, err = parseString(value); err != nil {
				return fail(err)
			}
			if _, err := addr.Parse("recado+upstream://" + selfID + "/agent"); err != nil {
				return fail(fmt.Errorf("invalid [self] id %q", selfID))
			}
			continue
		}
		if !inMachine || (key != "kind" && key != "target") {
			continue
		}
		if len(path) > 1 || keys[key] {
			return fail(fmt.Errorf("invalid or duplicate key %q", key))
		}
		keys[key] = true
		v, err := parseString(value)
		if err != nil {
			return fail(err)
		}
		m := &machines[len(machines)-1]
		if key == "kind" {
			m.Kind = v
		} else {
			m.Target = v
		}
	}
	if err := finish(); err != nil {
		return fail(err)
	}
	if machines == nil {
		machines = []Machine{}
	}
	return contents{machines: machines, settings: settings, selfID: selfID, hasSelf: hasSelf}, nil
}

// SelfID returns this installation's permanent id, the machine name other
// machines use in its Upstream addresses. The first call generates it and
// stores it in machines.toml as [self] id; it never changes afterwards.
func (r *Registry) SelfID() (string, error) {
	if c, err := r.read(); err != nil || c.selfID != "" {
		return c.selfID, err
	}
	lock, err := r.lock()
	if err != nil {
		return "", err
	}
	defer store.Unlock(lock)
	c, err := r.read()
	if err != nil || c.selfID != "" {
		return c.selfID, err
	}
	if c.hasSelf {
		// Adding a second [self] would make the file invalid.
		return "", fmt.Errorf("%s: self has no id: add one to a [self] table, or remove self", r.Path)
	}
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := strings.ToLower(base32.StdEncoding.EncodeToString(b[:]))
	data, err := os.ReadFile(r.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	nl := lineEnding(data)
	if len(data) > 0 {
		if data[len(data)-1] != '\n' {
			data = append(data, nl...)
		}
		data = append(data, nl...)
	}
	data = append(data, fmt.Appendf(nil, "[self]%sid = %s%s", nl, strconv.Quote(id), nl)...)
	if err := r.write(data); err != nil {
		return "", err
	}
	return id, nil
}

func (r *Registry) Lookup(name string) (Machine, error) {
	machines, err := r.List()
	if err != nil {
		return Machine{}, err
	}
	names := make([]string, 0, len(machines))
	for _, m := range machines {
		if m.Name == name {
			return m, nil
		}
		names = append(names, m.Name)
	}
	list := strings.Join(names, ", ")
	if list == "" {
		list = "none configured"
	}
	return Machine{}, fmt.Errorf("%w %q (configured: %s)", ErrUnknownMachine, name, list)
}

func (r *Registry) Add(name, kind, target string) error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer store.Unlock(lock)
	if len(name) > maxNameLen {
		return fmt.Errorf("%w: machine name too long (%d bytes; at most %d fit its relay state files)", ErrInvalidMachine, len(name), maxNameLen)
	}
	m := Machine{name, kind, target}
	if err := r.validate(m); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidMachine, err)
	}
	c, err := r.read()
	if err != nil {
		return err
	}
	if c.settings[name] {
		return fmt.Errorf("%w: %q is already a key under [machines]", ErrInvalidMachine, name)
	}
	for _, existing := range c.machines {
		if existing.Name == name {
			return fmt.Errorf("%w: machine %q already exists", ErrInvalidMachine, name)
		}
	}
	data, err := os.ReadFile(r.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	nl := lineEnding(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, nl...)
	}
	key := name
	if strings.Contains(name, ".") {
		key = strconv.Quote(name)
	}
	data = append(data, fmt.Appendf(nil, "%s[machines.%s]%skind = %s%starget = %s%s", nl, key, nl, strconv.Quote(kind), nl, strconv.Quote(target), nl)...)
	return r.write(data)
}

func (r *Registry) Remove(name string) error {
	lock, err := r.lock()
	if err != nil {
		return err
	}
	defer store.Unlock(lock)
	if _, err := r.Lookup(name); err != nil {
		return err
	}
	data, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	stmts, err := statements(string(data))
	if err != nil {
		return err
	}
	var out strings.Builder
	skip := false
	for _, st := range stmts {
		s := st.trimmed()
		if strings.HasPrefix(s, "[") {
			path, _, err := header(s)
			if err != nil {
				return err
			}
			// Nested tables belong to their machine and go with it.
			skip = len(path) > 1 && path[0] == "machines" && path[1] == name
		}
		if !skip || s == "" || strings.HasPrefix(s, "#") {
			out.WriteString(st.text)
		}
	}
	text := out.String()
	if strings.HasPrefix(string(data), "\ufeff") && !strings.HasPrefix(text, "\ufeff") {
		text = "\ufeff" + text
	}
	return r.write([]byte(text))
}

// lineEnding is the newline style of the first line in data, or a plain
// newline when there is none yet.
func lineEnding(data []byte) string {
	for i, b := range data {
		if b == '\n' {
			if i > 0 && data[i-1] == '\r' {
				return "\r\n"
			}
			return "\n"
		}
	}
	return "\n"
}

// lock uses a stable file because writing the registry replaces the TOML inode.
// It sits beside the file a link finally names, so every link to that file
// shares it.
func (r *Registry) lock() (*os.File, error) {
	path := atomicfile.FollowLinks(r.Path)
	var lock *os.File
	err := os.MkdirAll(atomicfile.Dir(path), 0o700)
	if err == nil {
		lock, err = store.LockFile(path+".lock", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r.Path, err)
	}
	return lock, nil
}

// write replaces the file the path finally names, so that a link to it stays.
func (r *Registry) write(data []byte) error {
	path := atomicfile.FollowLinks(r.Path)
	err := os.MkdirAll(atomicfile.Dir(path), 0o700)
	if err == nil {
		err = atomicfile.Write(path, data, store.FileMode)
	}
	// The error would otherwise name only the temporary file or the linked one.
	if err != nil {
		return fmt.Errorf("%s: %w", r.Path, err)
	}
	return nil
}
