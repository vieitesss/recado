package harness

import (
	"io"

	"github.com/vieitesss/recado/internal/store"
)

// HookRequest is one shim invocation. Store and Hold retain the installed
// Claude hook flags; adapters decide what they mean for their hook dialect.
type HookRequest struct {
	Event     string
	Input     io.Reader
	Env       []string
	Store     bool
	Hold      bool
	Model     string // the model the harness is running, when its shim reports it
	MessageID string // the queued message a message-read event names
	Launched  bool   // the harness session was started by a launcher (shims that overwrite the launcher pair)
	CWD       string // the session's directory (session-start)
	Moved     bool   // the session moved and goes on in another directory (session-start)
}

// HookResponse is the stdout dialect a harness expects from a hook. The
// delivery layer renders queued messages and builds the Stop decision; an
// adapter names only the decision word and the response it prints for hooks
// that are not a Stop hand-over.
type HookResponse struct {
	// StopDecision is the decision word a Stop hook returns to hand queued
	// messages over as the next turn: "block" for Claude Code and Codex,
	// "continue" for Antigravity. Empty keeps the standard shim report.
	StopDecision string
	// NonStop is the line this harness prints for a hook that is not a Stop
	// hand-over, such as Antigravity's "{}". Empty uses the standard shim
	// report.
	NonStop string
	// EmptyStop is the line this harness prints for a Stop hand-over with no
	// queued messages to hand over, such as Antigravity's "{}". Empty prints
	// nothing.
	EmptyStop string
}

// blockHandover is the Stop dialect Claude Code and Codex share.
var blockHandover = HookResponse{StopDecision: "block"}

// TurnEnd is what a turn-end does about the agent's state and mailbox.
type TurnEnd int

const (
	TurnEndDrain TurnEnd = iota // record idle, then push the stored messages
	TurnEndHold                 // claim unread messages without pushing; response hands them over
	TurnEndBusy                 // the turn ended without the session becoming pushable
	TurnEndIdle                 // record idle without draining or pushing
)

// HookPlan describes how to handle an invocation without giving adapters
// access to the store. A zero Response uses the standard shim report.
type HookPlan struct {
	Event      string // session-start, turn-start, turn-end, message-read, session-end, asking or resumed
	MessageID  string // the queued message a message-read event names
	AgentID    string // fallback when neither RECADO_ADDR nor the harness's own session signal names it
	ThreadID   string // full session id a hook names, when the adapter records one to match a revived thread
	Configure  func(*store.Agent) error
	KeepStored bool // release messages a session start cannot hand over
	// KeepSession marks a session-start of a session that goes on: its recorded
	// state, if it has one, and its mailbox stay as they are.
	KeepSession bool
	Ignore      bool // the hook is not about the session: record, drain and write nothing
	TurnEnd     TurnEnd
	Response    HookResponse
	// Silent makes the hook print nothing, for observational events whose
	// harness should not receive a response.
	Silent bool
	// TurnPrompt is the prompt a turn-start hook carried, when its dialect
	// reports one. Nil means the turn start proves every queued message
	// entered the turn, unless DeferRead leaves them for message-read;
	// otherwise only the queued messages it contains are read and the rest
	// return to stored for a later drain.
	TurnPrompt *string
	// DeferRead leaves queued messages unread at a turn start because the
	// harness reports each one reaching the model with message-read.
	DeferRead bool
	// ReplaceQueued makes a session start return what an earlier session of
	// the same process queued to stored before the new session drains it.
	ReplaceQueued bool
	// Process is the pid of the harness process this hook runs in, when the
	// adapter can tell. Zero means untellable: delivery keeps its usual
	// behavior.
	Process int
}

// Hooks is the optional lifecycle contract for an adapter whose hook dialect
// needs its own input, session preparation, delivery policy or response.
// FailOpen reports whether hook errors need the non-blocking exit code.
type Hooks interface {
	PrepareHook(HookRequest) (HookPlan, error)
	FailOpen() bool
}

// HookFailurePolicy is the optional capability of a harness that ignores a
// failed hook event because the event only observes the session: Claude Code
// and Codex's asking and resumed hooks report a prompt and a tool call without
// changing the session, so their failure must not block either.
type HookFailurePolicy interface {
	IgnoreFailure(event string) bool
}

// promptObservation reports whether event only observes a prompt, so a failed
// hook must not block the prompt or the tool call that ended it.
func promptObservation(event string) bool { return event == "asking" || event == "resumed" }
