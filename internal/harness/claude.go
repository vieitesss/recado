package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

const claudeTimeout = 2 * time.Second

// claudeVersionTimeout is how long `claude --version` may take before the
// release counts as unreadable.
const claudeVersionTimeout = 5 * time.Second

const (
	minClaudeVersion       = "2.1.224"
	provenClaudeVersion    = "2.1.310"
	interruptClaudeVersion = "2.1.335" // the first with the Interrupt hook
	hookCommandPrefix      = "recado hook claude"
)

// Claude is the Claude Code adapter. Claude Code binds a per-session inbox
// socket that starts a turn when the session is idle, but delivers a message
// inside the running turn when it is busy, so recado pushes only while idle: a
// message that arrives mid-turn waits for the Stop hook, which hands it back as
// the continuation prompt of a new turn.
type Claude struct {
	// Home is where the user's .claude lives; empty means the real home.
	Home string
	// release reads the release of the claude on PATH once: one recado command
	// asks for it more than once.
	release func() (string, error)
}

func (c *Claude) version() (string, error) {
	if c.release == nil {
		c.release = sync.OnceValues(claudeVersion)
	}
	return c.release()
}

func (c *Claude) Name() string { return "claude" }

// QueuesWhileBusy reports Claude Code's limit: its socket hands a message to
// the running turn at the next step, so recado never pushes mid-turn.
func (c *Claude) QueuesWhileBusy() bool { return false }

// ResumesOnBackgroundExit reports that Claude Code starts a turn when a
// background command ends.
func (c *Claude) ResumesOnBackgroundExit() bool { return true }

// SingleSession reports that Claude Code opens /clear, /new and /resume as a
// new session id in the same process, so the ids it registered before are gone.
func (c *Claude) SingleSession() bool { return true }

// SessionVars returns the variable Claude Code exports to every command it
// spawns.
func (c *Claude) SessionVars() []string { return []string{"CLAUDECODE"} }

// MatchesProcess reports whether command runs a Claude Code process.
func (c *Claude) MatchesProcess(command string) bool { return isClaudeProcess(command) }

// IgnoreFailure reports that Claude Code's asking and resumed hooks only
// observe a prompt, so a failure must not block it.
func (c *Claude) IgnoreFailure(event string) bool { return promptObservation(event) }

// DefaultHook is the ordinary shim protocol. The installed Claude flags also
// retain their historical meaning for callers without a custom hook dialect.
func DefaultHook(req HookRequest) HookPlan {
	plan := HookPlan{Event: req.Event, MessageID: req.MessageID, KeepStored: req.Event == "session-start" && req.Store}
	if req.Event == "turn-end" && req.Hold {
		plan.TurnEnd = TurnEndHold
		plan.Response = blockHandover
	}
	return plan
}

// PrepareHook owns Claude's hook input, session setup, delivery policy and
// Stop response. Only Claude reads stdin: the other shims need not close it.
func (c *Claude) PrepareHook(req HookRequest) (HookPlan, error) {
	input, err := io.ReadAll(req.Input)
	if err != nil {
		return HookPlan{}, err
	}
	if req.Event == "asking" || req.Event == "resumed" {
		plan := DefaultHook(req)
		plan.Silent = true
		var in struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(input, &in) == nil {
			if id := shortSessionID(in.SessionID, idHead); addr.ValidID(id) {
				plan.AgentID = id
			}
		}
		if plan.AgentID == "" {
			plan.Ignore = true
		}
		return plan, nil
	}
	plan := DefaultHook(req)
	var in struct {
		SessionID string  `json:"session_id"`
		Event     string  `json:"hook_event_name"`
		Source    string  `json:"source"`   // how a SessionStart's session began
		AgentID   *string `json:"agent_id"` // set when a subagent is what the hook is about
		Prompt    *string `json:"prompt"`
		Model     string  `json:"model"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) == nil {
		field := func(name string) json.RawMessage {
			if raw, ok := fields[name]; ok {
				return raw
			}
			for key, raw := range fields {
				if strings.EqualFold(key, name) {
					return raw
				}
			}
			return nil
		}
		decodeString := func(name string) string {
			raw := field(name)
			if raw == nil {
				return ""
			}
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return ""
			}
			return value
		}
		decodeOptionalString := func(name string) *string {
			raw := field(name)
			if raw == nil {
				return nil
			}
			var value *string
			if json.Unmarshal(raw, &value) != nil {
				return nil
			}
			return value
		}
		in.SessionID = decodeString("session_id")
		in.Event = decodeString("hook_event_name")
		in.Source = decodeString("source")
		in.AgentID = decodeOptionalString("agent_id")
		in.Prompt = decodeOptionalString("prompt")
		in.Model = decodeString("model")
	}
	var pid int
	configure := func(agent *store.Agent) error {
		if err := c.startIn(agent, req.Env, pid); err != nil {
			return err
		}
		if in.Model != "" {
			agent.Model = in.Model
		}
		return nil
	}
	plan.Configure = configure
	if in.SessionID != "" {
		if id := shortSessionID(in.SessionID, idHead); addr.ValidID(id) {
			plan.AgentID = id
		}
	}
	switch {
	case req.Event == "session-start" && in.Source == "compact":
		// The session goes on, in a turn or between turns. Nothing says
		// the turn is over, so one recado first hears of here is busy.
		plan.KeepSession = true
		plan.Configure = func(agent *store.Agent) error {
			if err := configure(agent); err != nil {
				return err
			}
			agent.State = store.AgentBusy
			return nil
		}
	case req.Event == "turn-start":
		// UserPromptSubmit names the prompt this turn carries. Claude Code
		// also starts turns from task notifications without that hook, so a
		// queued push outside this prompt must not be counted read.
		plan.TurnPrompt = in.Prompt
	case req.Event == "turn-end" && in.Event == "StopFailure" && in.AgentID != nil:
		// A subagent's turn failed; the session's own goes on.
		plan.Ignore = true
	case req.Event == "turn-end" && (in.Event == "StopFailure" || in.Event == "Interrupt"):
		// Stop does not run for these turns, and Claude Code ignores what
		// these hooks print. A push would start a turn right after the
		// user interrupted one, or against a failing API.
		plan.TurnEnd = TurnEndIdle
	}
	if !plan.Ignore {
		pid = claudePID()
		plan.Process = pid
	}
	return plan, nil
}

// FailOpen reports that Claude Code blocks a prompt or a stop when a hook
// command exits 2, which is how recado reports a usage error: a Claude Code
// hook must answer with a non-blocking error instead, so a broken recado cannot
// trap a human's prompt or a turn.
func (c *Claude) FailOpen() bool { return true }

// Shims is empty: Claude Code is installed by merging hook entries into its
// settings file, not by copying a file. See HookSettings.
func (c *Claude) Shims() ([]Shim, error) { return nil, nil }

// HookSettings is the hook configuration `recado skill setup` merges into
// ~/.claude/settings.json for the claude on PATH.
func (c *Claude) HookSettings() (skill.Hooks, error) {
	home := c.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return skill.Hooks{}, err
		}
	}
	return skill.Hooks{
		Path:   filepath.Join(home, ".claude", "settings.json"),
		Prefix: hookCommandPrefix,
		Entries: []skill.HookEntry{
			{Event: "SessionStart", Command: hookCommandPrefix + " session-start --store"},
			{Event: "UserPromptSubmit", Command: hookCommandPrefix + " turn-start"},
			{Event: "Stop", Command: hookCommandPrefix + " turn-end --hold"},
			{Event: "StopFailure", Command: hookCommandPrefix + " turn-end"},
			// Notification's permission_prompt matcher and PostToolUseFailure are
			// older than minClaudeVersion, so every supported release takes them.
			{Event: "Notification", Matcher: "permission_prompt", Command: hookCommandPrefix + " asking"},
			{Event: "PostToolUse", Command: hookCommandPrefix + " resumed"},
			{Event: "PostToolUseFailure", Command: hookCommandPrefix + " resumed"},
		},
		// The version gate is there because an older release does not take a
		// hook event it does not know well. Claude Code's changelog says that
		// before 2.1.101 one made the whole settings file be ignored, and its
		// 2.1.332 entry describes a dialog at start on older releases.
		Later: func() []skill.HookEntry {
			// A release that cannot be read gets only the hooks every supported
			// one has.
			version, err := c.version()
			if err != nil || !versionAtLeast(version, interruptClaudeVersion) {
				return nil
			}
			return []skill.HookEntry{{Event: "Interrupt", Command: hookCommandPrefix + " turn-end"}}
		},
	}, nil
}

// Check reports whether this machine can receive messages in Claude Code: the
// release carries the inbox socket, and recado's hooks are installed and
// current.
func (c *Claude) Check() error {
	version, err := c.version()
	if err != nil {
		return err
	}
	if !versionAtLeast(version, minClaudeVersion) {
		return fmt.Errorf("claude %s is older than %s, which first binds the messaging socket", version, minClaudeVersion)
	}
	// Hooks come before the proven release: setup fixes them, and every release
	// with Interrupt is newer than the proven one.
	hooks, err := c.HookSettings()
	if err != nil {
		return err
	}
	state, err := hooks.Inspect()
	if err != nil {
		return err
	}
	if state != skill.Current {
		return fmt.Errorf("%s: recado's hooks are %s; run recado skill setup", hooks.Path, state)
	}
	if !versionAtLeast(provenClaudeVersion, version) {
		return fmt.Errorf("claude %s is newer than %s, the newest release recado's messaging socket frame is proven on; the socket does not acknowledge admission, so a queued message may have been discarded", version, provenClaudeVersion)
	}
	return nil
}

// claudeVersion is the release of the claude on PATH.
func claudeVersion() (string, error) {
	path, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("claude is not on PATH: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), claudeVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	// A child of claude can hold the output open after claude is killed.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("claude --version: no answer within %s", claudeVersionTimeout)
	}
	// ErrWaitDelay means claude exited 0, so what it printed is its release,
	// even with a child of it still holding the output open.
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("claude --version: %w", err)
	}
	if fields := strings.Fields(string(out)); len(fields) > 0 {
		return fields[0], nil
	}
	return "", nil
}

func (c *Claude) start(agent *store.Agent, env []string) error {
	return c.startIn(agent, env, claudePID())
}

func (c *Claude) startIn(agent *store.Agent, env []string, pid int) error {
	if endpoint, ok := LookupEnv(env, "CLAUDE_CODE_MESSAGING_SOCKET"); ok {
		agent.Endpoint = endpoint
	}
	if token, ok := LookupEnv(env, "CLAUDE_CODE_MESSAGING_TOKEN"); ok {
		agent.Token = token
	}
	if pid > 0 {
		agent.PID = pid
	}
	agent.State = store.AgentIdle
	agent.StateTS = envelope.FormatTime(time.Now())
	return c.exportSessionEnv(env, agent.ID)
}

func (c *Claude) exportSessionEnv(env []string, id string) error {
	file, ok := LookupEnv(env, "CLAUDE_ENV_FILE")
	if !ok {
		return nil
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("claude: session env file: %w", err)
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "export RECADO_ADDR=%s\nexport %s=%s\n", id, HarnessEnv, c.Name())
	return err
}

// Push writes the session's inbox one frame, which Claude Code turns into a
// user turn. An idle session starts the turn at once.
//
// The socket has no admission reply: a write that leaves this machine proves
// nothing about what the session did with it. A dial or write error means the
// message did not arrive and the caller keeps it stored, but a message Claude
// Code discards (its cross-session inbound policy, rate limits, the duplicate
// filter) is indistinguishable from one it accepted. recado therefore claims
// less here than it does for the shims it ships itself: a push it recorded
// queued may have been discarded, and recado cannot tell.
func (c *Claude) Push(agent store.Agent, msg Outgoing) error {
	if agent.Endpoint == "" {
		return errors.New("claude: the session published no messaging socket at its start")
	}
	conn, err := net.DialTimeout("unix", agent.Endpoint, claudeTimeout)
	if err != nil {
		return fmt.Errorf("claude: dial %s: %w", agent.Endpoint, err)
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(claudeTimeout)); err != nil {
		return err
	}
	frames := make([]any, 0, 2)
	if agent.Token != "" {
		frames = append(frames, authFrame{"auth", agent.Token})
	}
	frames = append(frames, userFrame{"user", userMessage{"user", msg.Text}})
	var buf []byte
	for _, frame := range frames {
		line, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		buf = append(append(buf, line...), '\n')
	}
	if _, err := conn.Write(buf); err != nil {
		return fmt.Errorf("claude: write %s: %w", agent.Endpoint, err)
	}
	return nil
}

type authFrame struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

type userFrame struct {
	Type    string      `json:"type"`
	Message userMessage `json:"message"`
}

type userMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func claudePID() int {
	return claudeAncestor(os.Getppid(), processTable())
}

func claudeAncestor(start int, table map[int]process) int {
	return processAncestor(start, table, isClaudeProcess)
}

func processAncestor(start int, table map[int]process, match func(string) bool) int {
	for i, pid := 0, start; pid > 1 && i < 32; i++ {
		p, ok := table[pid]
		if !ok || p.parent == pid {
			return 0
		}
		if match(p.command) {
			return pid
		}
		pid = p.parent
	}
	return 0
}

type process struct {
	parent  int
	command string
}

func processTable() map[int]process {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil
	}
	table := make(map[int]process)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		table[pid] = process{parent: parent, command: strings.Join(fields[2:], " ")}
	}
	return table
}

func isClaudeProcess(command string) bool {
	base := filepath.Base(strings.TrimSpace(command))
	return base == "claude" || strings.HasPrefix(base, "claude-")
}
