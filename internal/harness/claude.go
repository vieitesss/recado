package harness

import (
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
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

const claudeTimeout = 2 * time.Second

const (
	minClaudeVersion    = "2.1.224"
	provenClaudeVersion = "2.1.310"
	hookCommandPrefix   = "recado hook claude"
)

// Claude is the Claude Code adapter. Claude Code binds a per-session inbox
// socket that starts a turn when the session is idle, but delivers a message
// inside the running turn when it is busy, so recado pushes only while idle: a
// message that arrives mid-turn waits for the Stop hook, which hands it back as
// the continuation prompt of a new turn.
type Claude struct {
	// Home is where the user's .claude lives; empty means the real home.
	Home string
}

func (c *Claude) Name() string { return "claude" }

// Detect reports the agent id when a Claude Code session prepared this process.
func (c *Claude) Detect(env []string) (string, bool) {
	if v, ok := lookupEnv(env, HarnessEnv); !ok || v != c.Name() {
		return "", false
	}
	raw, ok := lookupEnv(env, "RECADO_ADDR")
	if !ok {
		return "", false
	}
	self, err := addr.Parse(raw)
	if err != nil || !self.IsLocal() {
		return "", false
	}
	return self.Agent, true
}

// QueuesWhileBusy reports Claude Code's limit: its socket hands a message to
// the running turn at the next step, so recado never pushes mid-turn.
func (c *Claude) QueuesWhileBusy() bool { return false }

// SingleSession reports that Claude Code opens /clear, /new and /resume as a
// new session id in the same process, so the ids it registered before are gone.
func (c *Claude) SingleSession() bool { return true }

// DefaultHook is the ordinary shim protocol. The installed Claude flags also
// retain their historical meaning for callers without a custom hook dialect.
func DefaultHook(req HookRequest) HookPlan {
	plan := HookPlan{Event: req.Event, KeepPending: req.Event == "session-start" && req.Store}
	if req.Event == "turn-end" && req.Hold {
		plan.HoldTurn = true
		plan.WriteResponse = writeClaudeStop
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
	plan := DefaultHook(req)
	plan.Configure = func(agent *store.Agent) error { return c.start(agent, req.Env) }
	var in struct {
		SessionID string  `json:"session_id"`
		Prompt    *string `json:"prompt"`
	}
	if json.Unmarshal(input, &in) == nil {
		id := strings.ReplaceAll(in.SessionID, "-", "")
		if len(id) > 8 {
			id = id[:8]
		}
		if addr.ValidID(id) {
			plan.AgentID = id
		}
		// UserPromptSubmit names the prompt this turn carries. Claude Code
		// also starts turns from task notifications without that hook, so a
		// queued push outside this prompt must not be counted read.
		if req.Event == "turn-start" && in.Prompt != nil {
			plan.TurnPrompt = in.Prompt
		}
	}
	return plan, nil
}

func writeClaudeStop(w io.Writer, _ []store.Message, pending []store.Message, _ bool) error {
	if len(pending) == 0 {
		return nil
	}
	texts := make([]string, len(pending))
	for i, msg := range pending {
		texts[i] = envelope.Render(msg.Envelope, msg.Short)
	}
	out, err := json.Marshal(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{"block", strings.Join(texts, "\n\n")})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(out))
	return err
}

// FailOpen reports that Claude Code blocks a prompt or a stop when a hook
// command exits 2, which is how recado reports a usage error: a Claude Code
// hook must answer with a non-blocking error instead, so a broken recado cannot
// trap a human's prompt or a turn.
func (c *Claude) FailOpen() bool { return true }

// Shims is empty: Claude Code is installed by merging hook entries into its
// settings file, not by copying a file. See HookSettings.
func (c *Claude) Shims() []Shim { return nil }

// HookSettings is the hook configuration `recado skill setup` merges into
// ~/.claude/settings.json.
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
		},
	}, nil
}

// Check reports whether this machine can receive messages in Claude Code: the
// release carries the inbox socket, and recado's hooks are installed and
// current.
func (c *Claude) Check() error {
	path, err := exec.LookPath("claude")
	if err != nil {
		return fmt.Errorf("claude is not on PATH: %w", err)
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil {
		return fmt.Errorf("claude --version: %w", err)
	}
	version := ""
	if fields := strings.Fields(string(out)); len(fields) > 0 {
		version = fields[0]
	}
	if !versionAtLeast(version, minClaudeVersion) {
		return fmt.Errorf("claude %s is older than %s, which first binds the messaging socket", version, minClaudeVersion)
	}
	if !versionAtLeast(provenClaudeVersion, version) {
		return fmt.Errorf("claude %s is newer than %s, the newest release recado's messaging socket frame is proven on; the socket does not acknowledge admission, so a queued message may have been discarded", version, provenClaudeVersion)
	}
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
	return nil
}

func (c *Claude) start(agent *store.Agent, env []string) error {
	if endpoint, ok := lookupEnv(env, "CLAUDE_CODE_MESSAGING_SOCKET"); ok {
		agent.Endpoint = endpoint
	}
	if token, ok := lookupEnv(env, "CLAUDE_CODE_MESSAGING_TOKEN"); ok {
		agent.Token = token
	}
	if pid := claudePID(); pid > 0 {
		agent.PID = pid
	}
	agent.State = store.AgentIdle
	agent.StateTS = envelope.FormatTime(time.Now())
	return c.exportSessionEnv(env, agent.ID)
}

func (c *Claude) exportSessionEnv(env []string, id string) error {
	file, ok := lookupEnv(env, "CLAUDE_ENV_FILE")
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
