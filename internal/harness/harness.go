// Package harness adapts recado's delivery to a specific agent harness.
package harness

import (
	"os"
	"strconv"
	"strings"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

// HarnessEnv is how a shim tells recado's commands which harness they run in,
// and RECADO_ADDR which agent they run for. The shim sets both for the
// children of the agent process, so `recado send` knows its sender.
const HarnessEnv = "RECADO_HARNESS"

func versionAtLeast(v, want string) bool {
	got, ok := parseVersion(v)
	if !ok {
		return false
	}
	min, ok := parseVersion(want)
	if !ok {
		return false
	}
	for i := range min {
		if got[i] != min[i] {
			return got[i] > min[i]
		}
	}
	return true
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > len(out) {
		return out, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// LookupEnv reads a variable as os.Getenv does: the first occurrence wins.
// ok is false when the variable is missing or its first occurrence is empty.
func LookupEnv(env []string, name string) (string, bool) {
	prefix := name + "="
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, prefix); ok {
			return v, v != ""
		}
	}
	return "", false
}

// EnvHarness is the harness the environment declares, or empty when no shim
// declared one. A shim exports it to everything the agent spawns, so a harness
// started as a child inherits the name of the harness that started it.
func EnvHarness(env []string) string {
	name, _ := LookupEnv(env, HarnessEnv)
	return name
}

// Outgoing is one message the delivery layer hands to a harness: the envelope
// itself and the text the agent reads, rendered with the recipient's own short
// id. The delivery layer renders, so an adapter never reads the store.
type Outgoing struct {
	Envelope envelope.Envelope
	Text     string
}

// Harness delivers messages into one kind of agent harness: it holds the only
// per-harness delivery logic, and each harness adds a thin shim that calls
// `recado hook <name> ...`.
type Harness interface {
	Name() string
	// QueuesWhileBusy reports whether Push may run mid-turn.
	QueuesWhileBusy() bool
	// ResumesOnBackgroundExit reports whether the harness is known to start a
	// turn when a command its agent left running in the background ends.
	ResumesOnBackgroundExit() bool
	// Push hands one message to the agent as a new user turn.
	Push(agent store.Agent, msg Outgoing) error
	// Shims are the files `recado skill setup` installs for this harness.
	Shims() ([]Shim, error)
	// Check reports version and install health.
	Check() error
}

// SessionSignal is the optional capability of a harness that names its Session
// in the environment of the commands it spawns, without recado's own
// RECADO_HARNESS and RECADO_ADDR. Antigravity exports
// ANTIGRAVITY_CONVERSATION_ID and Codex CODEX_THREAD_ID.
type SessionSignal interface {
	SessionID(env []string) (agentID string, ok bool)
}

// Shim is one file a harness needs installed.
type Shim struct {
	Path    string
	Content []byte
	Mode    os.FileMode
}

// Settings is the optional capability of a harness installed by merging hook
// entries into a JSON settings file rather than by copying a shim file.
type Settings interface {
	HookSettings() (skill.Hooks, error)
}

// SingleSession is the optional capability of a harness whose process runs one
// session at a time. Claude Code and Pi open /clear, /new or /resume as a new
// session id in the same process, so the ids that process registered before
// belong to no session any more. OpenCode's shared server runs several at once
// and reports false.
type SingleSession interface {
	// SingleSession reports whether a process of this harness runs one session.
	SingleSession() bool
}

// EndpointCapturer is the optional capability of a harness whose push endpoint
// and token are not exposed to lifecycle hooks, only to commands spawned inside
// a session. Non-hook CLI invocations call SessionEndpoint to passively arm
// idle pushes for the caller's live session.
type EndpointCapturer interface {
	SessionEndpoint(env []string) (endpoint, token string, ok bool)
}

// SessionVars is the optional capability of a harness that exports variables
// about its session to every command it spawns. The launcher unsets them all
// so a nested session does not inherit the outer one.
type SessionVars interface {
	SessionVars() []string
}

// ProcessMatcher is the optional capability of a harness that names the
// executable its process runs as, so identity can find the innermost harness
// in the process chain.
type ProcessMatcher interface {
	MatchesProcess(command string) bool
}

// EndpointRule is the optional capability of a harness whose push endpoint
// names its session, so refreshing the stored endpoint must keep the same
// session. Antigravity's endpoint is the language-server address and
// conversation id joined by "/".
type EndpointRule interface {
	// MayReplaceEndpoint reports whether captured may replace stored without
	// moving the agent to another session. An empty stored endpoint records no
	// session yet.
	MayReplaceEndpoint(stored, captured string) bool
}

// Set is the harnesses this binary knows.
type Set []Harness

// Default is the harnesses built into recado.
func Default() Set { return Set{&Pi{}, &Claude{}, &OpenCode{}, &Agy{}, &Codex{}} }

// Lookup finds the harness with this name.
func (s Set) Lookup(name string) (Harness, bool) {
	for _, h := range s {
		if h.Name() == name {
			return h, true
		}
	}
	return nil, false
}
