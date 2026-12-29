// Package machine manages the configured transports to other machines.
package machine

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	peers    []Peer
	// upstreams are the [upstreams.NAME] tables; see Upstream.
	upstreams []Upstream
	// settings are the keys set directly under [machines], whose names Add
	// cannot use for a table.
	settings map[string]bool
	selfID   string // [self] id, empty when there is none
	listen   string // [self] listen as host:port, empty when there is none
	hasSelf  bool   // the file defines self, with or without an id
	// data is the file as read, and selfEnd the offset in it just after the
	// [self] table header, 0 when there is no such table.
	data    []byte
	selfEnd int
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
		return contents{machines: []Machine{}, peers: []Peer{}}, nil
	}
	if err != nil {
		return contents{}, err
	}
	var machines []Machine
	var peers []Peer
	var upstreams []Upstream
	var peerLines []int
	var selfID, listen string
	inSelf, hasSelf, hasListen := false, false, false
	seen := map[string]bool{}
	seenPeers := map[string]bool{}
	seenUpstreams := map[string]bool{}
	keys := map[string]bool{}
	settings := map[string]bool{}
	line, end, selfEnd := 0, 0, 0
	top, inMachines, inMachine, inPeers, inPeer := true, false, false, false, false
	inUpstream := false
	failAt := func(line int, err error) (contents, error) {
		return contents{}, fmt.Errorf("%s:%d: %w", r.Path, line, err)
	}
	fail := func(err error) (contents, error) { return failAt(line, err) }
	finish := func() error {
		if inMachine && len(machines) > 0 {
			return r.validate(machines[len(machines)-1])
		}
		if inPeer && len(peers) > 0 {
			return validatePeer(peers[len(peers)-1])
		}
		if inUpstream {
			return validateUpstream(upstreams[len(upstreams)-1])
		}
		return nil
	}
	stmts, err := statements(string(data))
	if err != nil {
		line = stmts[len(stmts)-1].line
		return fail(err)
	}
	for _, st := range stmts {
		line = st.line
		end += len(st.text)
		s := st.trimmed()
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "[") {
			if err := finish(); err != nil {
				if inPeer && len(peerLines) > 0 {
					return failAt(peerLines[len(peerLines)-1], err)
				}
				return fail(err)
			}
			path, array, err := header(s)
			if err != nil {
				return fail(err)
			}
			top = false
			inMachines = len(path) == 1 && path[0] == "machines"
			inMachine = len(path) == 2 && path[0] == "machines"
			inPeers = len(path) == 1 && path[0] == "peers"
			inPeer = len(path) == 2 && path[0] == "peers"
			if array && (inMachines || inMachine || inPeers || inPeer) {
				return fail(fmt.Errorf("invalid table %q", s))
			}
			inSelf = len(path) == 1 && path[0] == "self"
			if inSelf {
				if array || hasSelf {
					return fail(fmt.Errorf("invalid or duplicate table %q", s))
				}
				hasSelf = true
				selfEnd = end
			}
			inUpstream = len(path) == 2 && path[0] == "upstreams"
			if array && inUpstream {
				return fail(fmt.Errorf("invalid table %q", s))
			}
			if !inMachine && !inPeer && !inUpstream {
				continue
			}
			name := path[1]
			if inMachine {
				if seen[name] {
					return fail(fmt.Errorf("duplicate machine %q", name))
				}
				seen[name] = true
				machines = append(machines, Machine{Name: name})
			} else if inUpstream {
				if seenUpstreams[name] {
					return fail(fmt.Errorf("duplicate upstream %q", name))
				}
				seenUpstreams[name] = true
				upstreams = append(upstreams, Upstream{Name: name})
			} else {
				if seenPeers[name] {
					return fail(fmt.Errorf("duplicate peer %q", name))
				}
				if err := validatePeerName(name); err != nil {
					return fail(err)
				}
				seenPeers[name] = true
				peers = append(peers, Peer{Name: name})
				peerLines = append(peerLines, line)
			}
			keys = map[string]bool{}
			continue
		}
		path, value, err := cutKey(s)
		if err != nil || !strings.HasPrefix(value, "=") {
			return fail(fmt.Errorf("invalid line %q", s))
		}
		key := path[0]
		if inPeer && len(peerLines) > 0 {
			peerLines[len(peerLines)-1] = line
		}
		// A machine or peer written as a key would be lost if ignored: at the
		// top level, or under its table an inline one or a dotted field.
		last := path[len(path)-1]
		value = strings.TrimSpace(value[1:])
		definesMachine := inMachines && (len(path) > 1 && (last == "kind" || last == "target") ||
			strings.HasPrefix(value, "{") && inlineTableHas(value, "kind", "target"))
		definesPeer := inPeers && (len(path) > 1 && (last == "id" || last == "address" || last == "key") ||
			strings.HasPrefix(value, "{") && inlineTableHas(value, "id", "address", "key"))
		if top && key == "machines" || definesMachine {
			return fail(fmt.Errorf("invalid key %q: write a [machines.NAME] table", key))
		}
		if top && key == "peers" || definesPeer {
			return fail(fmt.Errorf("invalid key %q: write a [peers.NAME] table", key))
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
		if inSelf && key == "listen" {
			if len(path) > 1 || hasListen {
				return fail(fmt.Errorf("invalid or duplicate key %q", key))
			}
			v, err := parseString(value)
			if err != nil {
				return fail(err)
			}
			if listen, err = normalizeListen(v); err != nil {
				return fail(err)
			}
			hasListen = true
			continue
		}
		if inPeer {
			if key != "id" && key != "address" && key != "key" {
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
			p := &peers[len(peers)-1]
			switch key {
			case "id":
				if err := validatePeerID(v); err != nil {
					return fail(err)
				}
				p.ID = v
			case "address":
				if p.Address, err = normalizePeerAddress(v); err != nil {
					return fail(err)
				}
			case "key":
				if !validFingerprint(v) {
					return fail(fmt.Errorf("invalid peer key fingerprint %q for peer %q", v, p.Name))
				}
				p.Key = v
			}
			continue
		}
		if inUpstream && key == "id" {
			if len(path) > 1 || keys[key] {
				return fail(fmt.Errorf("invalid or duplicate key %q", key))
			}
			keys[key] = true
			if upstreams[len(upstreams)-1].ID, err = parseString(value); err != nil {
				return fail(err)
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
		if inPeer && len(peerLines) > 0 {
			return failAt(peerLines[len(peerLines)-1], err)
		}
		return fail(err)
	}
	names := map[string]string{}
	for _, m := range machines {
		names[m.Name] = "machine"
	}
	for i, p := range peers {
		if selfID != "" && p.Name == selfID {
			return failAt(peerLines[i], fmt.Errorf("peer name %q is this machine's [self] id", p.Name))
		}
		if selfID != "" && p.ID == selfID {
			return failAt(peerLines[i], fmt.Errorf("peer id %q is this machine's [self] id", p.ID))
		}
		names[p.Name] = "peer"
	}
	peerIDs := map[string]string{}
	for i, p := range peers {
		if other, ok := peerIDs[p.ID]; ok {
			return failAt(peerLines[i], fmt.Errorf("duplicate peer id %q (used by %q)", p.ID, other))
		}
		peerIDs[p.ID] = p.Name
	}
	for i, p := range peers {
		if source, ok := names[p.ID]; ok && p.ID != p.Name {
			return failAt(peerLines[i], fmt.Errorf("peer id %q equals a %s name %q", p.ID, source, p.ID))
		}
		if other, ok := peerIDs[p.Name]; ok && other != p.Name {
			return failAt(peerLines[i], fmt.Errorf("peer name %q equals the id of peer %q", p.Name, other))
		}
	}
	if machines == nil {
		machines = []Machine{}
	}
	if peers == nil {
		peers = []Peer{}
	}
	return contents{machines: machines, peers: peers, upstreams: upstreams, settings: settings, selfID: selfID, listen: listen, hasSelf: hasSelf, data: data, selfEnd: selfEnd}, nil
}

// SelfListen returns the [self] listen address as host:port, including the
// default port when the file omits it, or "" when the file has no listen.
func (r *Registry) SelfListen() (string, error) {
	c, err := r.read()
	return c.listen, err
}

// SelfIDIfSet returns this installation's permanent id when machines.toml
// already has one. It never creates or changes the file.
func (r *Registry) SelfIDIfSet() (string, error) {
	c, err := r.read()
	return c.selfID, err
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
	if c.hasSelf && c.selfEnd == 0 {
		// Adding a [self] table would define self a second time.
		return "", fmt.Errorf("%s: self has no id: add one to a [self] table, or remove self", r.Path)
	}
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := strings.ToLower(base32.StdEncoding.EncodeToString(b[:]))
	if err := r.write(withSelfID(c.data, c.selfEnd, id)); err != nil {
		return "", err
	}
	return id, nil
}

// withSelfID returns data with the id as the first line of the [self] table
// whose header ends at selfEnd, or in a new table at the end when selfEnd is 0.
// Every byte of data stays.
func withSelfID(data []byte, selfEnd int, id string) []byte {
	nl := lineEnding(data)
	line := "id = " + strconv.Quote(id)
	if selfEnd == 0 {
		if len(data) > 0 {
			if data[len(data)-1] != '\n' {
				data = append(data, nl...)
			}
			data = append(data, nl...)
		}
		return append(data, "[self]"+nl+line+nl...)
	}
	if header := data[:selfEnd]; header[selfEnd-1] == '\n' {
		line += lineEnding(header[bytes.LastIndexByte(header[:selfEnd-1], '\n')+1:])
	} else {
		line = nl + line
	}
	return slices.Insert(data, selfEnd, []byte(line)...)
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
	if c.selfID != "" && name == c.selfID {
		return fmt.Errorf("%w: name %q is this machine's [self] id", ErrInvalidMachine, name)
	}
	for _, p := range c.peers {
		if p.ID == name && p.Name != name {
			return fmt.Errorf("%w: name %q is the id of peer %q", ErrInvalidMachine, name, p.Name)
		}
	}
	data, err := os.ReadFile(r.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if data, err = removeTables(data, name, "upstreams"); err != nil {
		return err
	}
	nl := lineEnding(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, nl...)
	}
	key := tableKey(name)
	data = append(data, fmt.Appendf(nil, "%s[machines.%s]%skind = %s%starget = %s%s", nl, key, nl, strconv.Quote(kind), nl, strconv.Quote(target), nl)...)
	return r.write(data)
}

func (r *Registry) Remove(name string) error {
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
	seen := map[string]bool{}
	var names []string
	for _, m := range c.machines {
		if !seen[m.Name] {
			seen[m.Name] = true
			names = append(names, m.Name)
		}
		if m.Name == name {
			found = true
		}
	}
	for _, p := range c.peers {
		if !seen[p.Name] {
			seen[p.Name] = true
			names = append(names, p.Name)
		}
		if p.Name == name {
			found = true
		}
	}
	for _, u := range c.upstreams {
		if !seen[u.Name] {
			seen[u.Name] = true
			names = append(names, u.Name)
		}
		if u.Name == name {
			found = true
		}
	}
	if !found {
		sort.Strings(names)
		list := strings.Join(names, ", ")
		if list == "" {
			list = "none configured"
		}
		return fmt.Errorf("%w %q (configured: %s)", ErrUnknownMachine, name, list)
	}
	raw, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	data, err := removeTables(raw, name, "machines", "peers", "upstreams")
	if err != nil {
		return err
	}
	return r.write(data)
}

func removeTables(data []byte, name string, tables ...string) ([]byte, error) {
	stmts, err := statements(string(data))
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	skip := false
	for _, st := range stmts {
		s := st.trimmed()
		if strings.HasPrefix(s, "[") {
			path, _, err := header(s)
			if err != nil {
				return nil, err
			}
			// Nested tables belong to their machine or peer and go with it.
			skip = len(path) > 1 && path[1] == name && slices.Contains(tables, path[0])
		}
		if !skip || s == "" || strings.HasPrefix(s, "#") {
			out.WriteString(st.text)
		}
	}
	text := out.String()
	if strings.HasPrefix(string(data), "\ufeff") && !strings.HasPrefix(text, "\ufeff") {
		text = "\ufeff" + text
	}
	return []byte(text), nil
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
