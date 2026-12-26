package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
)

// Identity decides which Agent one invocation is. It holds ADR 0006's
// precedence in one place: the harness RECADO_HARNESS names, the launcher's
// RECADO_ADDR override, each harness's own session signal, and the process
// chain that picks the innermost of several native signals.
type Identity struct {
	Harnesses Set
	Env       []string

	// start and processes pin the process chain in tests. Zero values read
	// this process's parent and the real process table.
	start     int
	processes func() map[int]process
	// KnownAgent, when set, reports whether an agent id has a registry entry.
	// A CODEX_THREAD_ID naming one wins over RECADO_ADDR in Whoami.
	KnownAgent func(id string) bool
}

// Whoami returns the Address the invocation runs as for whoami, send and ask.
func (i Identity) Whoami() (addr.Address, error) {
	marker := EnvHarness(i.Env)
	if marker == "" {
		if _, hasAddr := lookupEnv(i.Env, "RECADO_ADDR"); hasAddr {
			if id, ok := i.knownCodexThread(); ok {
				return addr.Local(id), nil
			}
		}
		pair, ok, err := i.launcherAddr()
		if err != nil {
			return addr.Address{}, err
		}
		if ok {
			return pair, nil
		}
		if id, ok := i.detectNative(""); ok {
			return addr.Local(id), nil
		}
		return addr.Address{}, errUnknownIdentity()
	}

	pair, pairOK, pairErr := i.launcherAddr()
	var named Harness
	var namedID string
	var namedNative bool
	hasNamed := false
	if h, ok := i.Harnesses.Lookup(marker); ok {
		named, hasNamed = h, true
		namedID, namedNative = nativeSessionID(named, i.Env)
	}
	_, fromSettings := named.(Settings)
	// Codex and Agy export no pair of their own. A pair beside their marker
	// came from a parent session, so their own session signal names them.
	if hasNamed && fromSettings && namedNative {
		pair, pairOK, pairErr = addr.Address{}, false, nil
	}
	found := make([]detection, 0, len(i.Harnesses)+2)
	for _, h := range i.Harnesses {
		if h.Name() == marker {
			continue
		}
		if id, ok := nativeSessionID(h, i.Env); ok {
			found = append(found, detection{harness: h, id: id, native: true})
		}
	}
	if hasNamed && pairOK && pair.IsLocal() {
		found = append(found, detection{harness: named, id: pair.Agent, named: true})
	}
	if hasNamed && namedNative {
		found = append(found, detection{harness: named, id: namedID, named: true, native: true})
	}
	if len(found) == 0 {
		if pairErr != nil {
			return addr.Address{}, pairErr
		}
		if pairOK {
			return pair, nil
		}
		return addr.Address{}, errUnknownIdentity()
	}
	return addr.Local(i.innermost(found).id), nil
}

func errUnknownIdentity() error {
	return fmt.Errorf("cannot tell which agent this is: set RECADO_ADDR or run inside a supported harness")
}

// HookAgent returns the Agent id a lifecycle hook for h names. fallback is the
// id its hook payload carried, when any.
func (i Identity) HookAgent(h Harness, fallback string) (string, error) {
	marker := EnvHarness(i.Env)
	// A shim runs its own hook with its own pair. A harness installed through
	// its settings file runs hooks in the environment it started with, so there
	// a pair naming that harness came from a parent session.
	_, fromSettings := h.(Settings)
	codexEnv := hasCodexSessionEnv(i.Env)
	// A Codex hook that sees Codex's shell variables is running in a Codex
	// nested inside another Codex: the variable names the parent and the
	// payload names this session, so neither a launcher address nor the
	// variable can identify this hook.
	nestedCodex := codexEnv && h.Name() == "codex"
	if !(codexEnv && fromSettings) && (marker == "" || (marker == h.Name() && !fromSettings)) {
		self, ok, err := i.launcherAddr()
		if err != nil {
			return "", err
		}
		if ok {
			if !self.IsLocal() {
				return "", fmt.Errorf("%s: machines not supported yet", self)
			}
			return self.Agent, nil
		}
	}
	var id string
	var ok bool
	if !nestedCodex {
		id, ok = nativeSessionID(h, i.Env)
	}
	if !ok && fallback != "" {
		id, ok = fallback, true
	}
	if !ok {
		return "", fmt.Errorf("harness %s did not report an agent id; set RECADO_ADDR", h.Name())
	}
	if !addr.ValidID(id) {
		return "", fmt.Errorf("harness %s detected a bad agent id %q", h.Name(), id)
	}
	return id, nil
}

// LaunchedBy returns the creator's address from RECADO_MANAGER when this hook
// belongs to the Subagent a launcher started, and empty for a session nested
// inside another agent. A launcher always sets RECADO_ADDR, so without it
// there is no creator. Shims that overwrite RECADO_ADDR and RECADO_HARNESS for
// their own hooks pass launched; every other harness can tell from the pair
// ADR 0006 says a launcher leaves: RECADO_ADDR with no RECADO_HARNESS.
func (i Identity) LaunchedBy(launched bool) string {
	manager, ok := lookupEnv(i.Env, "RECADO_MANAGER")
	if !ok {
		return ""
	}
	if _, ok := lookupEnv(i.Env, "RECADO_ADDR"); !ok {
		return ""
	}
	marker := EnvHarness(i.Env)
	if hasCodexSessionEnv(i.Env) && (marker == "" || i.settingsMarker(marker)) {
		return ""
	}
	if launched || marker == "" {
		return manager
	}
	return ""
}

// CaptureAgent returns the Agent id a passive endpoint capture for h names. A
// malformed or remote RECADO_ADDR is ignored rather than failing the command,
// so the command still reports its own session.
func (i Identity) CaptureAgent(h Harness) (string, bool) {
	marker := EnvHarness(i.Env)
	if marker == "" || marker == h.Name() {
		if self, ok, err := i.launcherAddr(); err == nil && ok && self.IsLocal() {
			return self.Agent, true
		}
	}
	id, ok := nativeSessionID(h, i.Env)
	if !ok || !addr.ValidID(id) {
		return "", false
	}
	return id, true
}

func (i Identity) settingsMarker(marker string) bool {
	h, ok := i.Harnesses.Lookup(marker)
	if !ok {
		return false
	}
	_, fromSettings := h.(Settings)
	return fromSettings
}

func (i Identity) launcherAddr() (addr.Address, bool, error) {
	raw, ok := lookupEnv(i.Env, "RECADO_ADDR")
	if !ok {
		return addr.Address{}, false, nil
	}
	self, err := addr.Parse(raw)
	if err != nil {
		return addr.Address{}, false, fmt.Errorf("RECADO_ADDR: %v", err)
	}
	return self, true, nil
}

// detectNative asks every harness but the one named except whether its own
// session signal names the Agent. When several answer, the innermost process
// in the calling chain wins; Default order stands when the chain names none.
func (i Identity) detectNative(except string) (string, bool) {
	var found []detection
	for _, h := range i.Harnesses {
		if h.Name() == except {
			continue
		}
		if id, ok := nativeSessionID(h, i.Env); ok {
			found = append(found, detection{harness: h, id: id, native: true})
		}
	}
	if len(found) == 0 {
		return "", false
	}
	return i.innermost(found).id, true
}

func (i Identity) innermost(found []detection) detection {
	if len(found) == 1 {
		return found[0]
	}
	table := i.chainTable()
	var matched []detection
	for n, pid := 0, i.chainStart(); pid > 1 && n < 32; n++ {
		p, ok := table[pid]
		if !ok || p.parent == pid {
			break
		}
		for _, d := range found {
			if matchesHarnessProcess(d.harness.Name(), p.command) {
				matched = append(matched, d)
				break
			}
		}
		pid = p.parent
	}
	for idx, d := range matched {
		if !d.named || d.native || namedIsBacked(found, d, matched[idx+1:]) {
			return d
		}
	}
	return found[0]
}

// namedIsBacked reports whether every other harness whose own signal sees this
// session appears further out in the chain than the harness RECADO_HARNESS
// names. Otherwise one of them may be the unrecognised process nearer by, so
// the named harness must not take the answer. Only a named harness whose sole
// evidence is the RECADO_ADDR pair needs this guard; a named harness with its
// own native signal competes in the chain like any two native signals.
func namedIsBacked(found []detection, named detection, further []detection) bool {
	shown := make(map[string]bool, len(further))
	for _, d := range further {
		shown[d.harness.Name()] = true
	}
	for _, d := range found {
		if !d.native || d.harness.Name() == named.harness.Name() {
			continue
		}
		if !shown[d.harness.Name()] {
			return false
		}
	}
	return true
}

func (i Identity) chainStart() int {
	if i.start != 0 {
		return i.start
	}
	return os.Getppid()
}

func (i Identity) chainTable() map[int]process {
	if i.processes != nil {
		return i.processes()
	}
	return processTable()
}

// knownCodexThread returns the agent id of the Codex thread in this
// environment, when the registry knows that agent. The thread names the
// innermost Codex even though RECADO_ADDR may still name the outer session
// that launched it, so a known entry here wins over that address.
func (i Identity) knownCodexThread() (string, bool) {
	if i.KnownAgent == nil {
		return "", false
	}
	thread, ok := lookupEnv(i.Env, "CODEX_THREAD_ID")
	if !ok {
		return "", false
	}
	id := shortSessionID(strings.ToLower(strings.TrimSpace(thread)), idTail)
	if !addr.ValidID(id) || !i.KnownAgent(id) {
		return "", false
	}
	return id, true
}

// hasCodexSessionEnv reports whether a shell inherited Codex's session
// variables. Codex exports both to every command it spawns, so a hook that
// sees either was started from a Codex command and its RECADO_ADDR belongs to
// that outer session. A blank value counts as unset, as Codex.SessionID treats
// it; any non-blank value counts as set even when it names no valid id.
func hasCodexSessionEnv(env []string) bool {
	for _, name := range []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID"} {
		if value, ok := lookupEnv(env, name); ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func nativeSessionID(h Harness, env []string) (string, bool) {
	signal, ok := h.(SessionSignal)
	if !ok {
		return "", false
	}
	return signal.SessionID(env)
}

// idPart is the end of a session id an agent id is cut from.
type idPart int

const (
	idHead idPart = iota
	// idTail is Codex's: its ids are UUIDv7, whose first 48 bits are a
	// timestamp, so sessions started in the same minute share a head and only
	// the random tail tells them apart.
	idTail
)

// shortSessionID turns a harness's session id into the 8-character agent id
// people type as a recipient: dashes removed, cut from one end. Trimming and
// case are the caller's: ids name mailboxes on disk, so each harness keeps the
// rule it has always had.
func shortSessionID(sessionID string, part idPart) string {
	id := strings.ReplaceAll(sessionID, "-", "")
	if len(id) <= 8 {
		return id
	}
	if part == idTail {
		return id[len(id)-8:]
	}
	return id[:8]
}

type detection struct {
	harness Harness
	id      string
	named   bool
	native  bool
}

var harnessProcesses = map[string]func(string) bool{
	"agy":      isAgyProcess,
	"claude":   isClaudeProcess,
	"codex":    func(command string) bool { return isProcess(command, "codex") },
	"opencode": func(command string) bool { return isProcess(command, "opencode") },
	"pi":       func(command string) bool { return isProcess(command, "pi") },
}

func matchesHarnessProcess(name, command string) bool {
	match, ok := harnessProcesses[name]
	return ok && match(command)
}

func isProcess(command string, names ...string) bool {
	base := filepath.Base(strings.TrimSpace(command))
	for _, name := range names {
		if base == name {
			return true
		}
	}
	return false
}
