package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

const codexTimeout = 5 * time.Second

const (
	minCodexVersion        = "0.150.0"
	provenCodexVersion     = "0.160.1"
	codexHookCommandPrefix = "recado hook codex"
	codexThreadIDVar       = "CODEX_THREAD_ID"
	codexSessionIDVar      = "CODEX_SESSION_ID"
)

// Codex is the Codex CLI adapter. Its lifecycle hooks register the session,
// mark turns busy and idle, report a permission prompt as asking and the tool
// that follows it as resumed, and hand waiting messages back through Stop's
// block decision. An idle session accepts a message through `codex queue`,
// which needs the thread's full session id: Codex rejects the short id, so the
// session-start hook records the UUID as the push endpoint.
type Codex struct {
	// Home is the Codex home, the directory $CODEX_HOME names; empty means the
	// variable, then ~/.codex.
	Home string
}

func (c *Codex) Name() string { return "codex" }

// SessionID reports the agent id from the thread id Codex exports to every
// shell command it spawns, so no session env file is needed. A hook usually
// has no such variable and reads its own session id from stdin; a hook that
// sees one belongs to a Codex started from another Codex command, whose
// variable names the outer Codex.
func (c *Codex) SessionID(env []string) (string, bool) {
	threadID, ok := LookupEnv(env, codexThreadIDVar)
	if !ok {
		threadID, ok = LookupEnv(env, codexSessionIDVar)
	}
	if !ok {
		return "", false
	}
	id := shortSessionID(strings.ToLower(strings.TrimSpace(threadID)), idTail)
	if !addr.ValidID(id) {
		return "", false
	}
	return id, true
}

// SessionVars returns the variables Codex exports to every command it spawns.
func (c *Codex) SessionVars() []string {
	return []string{codexThreadIDVar, codexSessionIDVar}
}

// QueuesWhileBusy reports Codex's limit: a queued message becomes a new turn
// once the running one ends, so recado pushes only while idle and lets Stop
// hand over messages that arrived mid-turn.
func (c *Codex) QueuesWhileBusy() bool { return false }

// ResumesOnBackgroundExit is false: Codex is not known to start a turn when a
// background command ends.
func (c *Codex) ResumesOnBackgroundExit() bool { return false }

// SingleSession reports that a process of this harness runs one session. Codex
// runs them all: hooks are spawned by the shared `codex app-server`, so every
// session's hook records the same parent pid. Starting one session retires
// none of the others; each thread is marked gone only by its own SessionEnd,
// and a turn hook of that thread brings it back.
func (c *Codex) SingleSession() bool { return false }

// FailOpen reports that a broken hook must not block the user's Codex session.
func (c *Codex) FailOpen() bool { return true }

// IgnoreFailure reports that Codex's asking and resumed hooks only observe a
// prompt, so a failure must not block it.
func (c *Codex) IgnoreFailure(event string) bool { return promptObservation(event) }

// MatchesProcess reports whether command runs a Codex process.
func (c *Codex) MatchesProcess(command string) bool { return isProcess(command, "codex") }

// Shims is empty: Codex is installed by merging hook entries into its hooks
// file. See HookSettings.
func (c *Codex) Shims() ([]Shim, error) { return nil, nil }

// HookSettings is the hook configuration `recado skill setup` merges into
// $CODEX_HOME/hooks.json, beside whatever the user wrote there.
func (c *Codex) HookSettings() (skill.Hooks, error) {
	home, err := c.homeDir()
	if err != nil {
		return skill.Hooks{}, err
	}
	return skill.Hooks{
		Path:   filepath.Join(home, "hooks.json"),
		Prefix: codexHookCommandPrefix,
		Entries: []skill.HookEntry{
			{Event: "SessionStart", Command: codexHookCommandPrefix + " session-start --store"},
			{Event: "UserPromptSubmit", Command: codexHookCommandPrefix + " turn-start"},
			{Event: "Stop", Command: codexHookCommandPrefix + " turn-end --hold"},
			{Event: "Interrupt", Command: codexHookCommandPrefix + " interrupt"},
			{Event: "SessionEnd", Command: codexHookCommandPrefix + " session-end"},
			// PermissionRequest runs before Codex asks for approval, including while
			// its automatic review runs; PostToolUse runs once per tool call after
			// an approved tool ends. No matcher matches every tool.
			{Event: "PermissionRequest", Command: codexHookCommandPrefix + " asking"},
			{Event: "PostToolUse", Command: codexHookCommandPrefix + " resumed"},
		},
	}, nil
}

type codexHookInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Model     string `json:"model"`
}

// PrepareHook owns Codex's hook input, session configuration, delivery policy
// and Stop response.
func (c *Codex) PrepareHook(req HookRequest) (HookPlan, error) {
	input, err := io.ReadAll(req.Input)
	if err != nil {
		return HookPlan{}, err
	}
	var in codexHookInput
	_ = json.Unmarshal(input, &in)

	threadID := strings.TrimSpace(in.SessionID)
	if req.Event == "asking" || req.Event == "resumed" {
		// Both observe a prompt inside the turn: they never register a session
		// and stay silent so a failed observation cannot block Codex.
		plan := HookPlan{Event: req.Event, ThreadID: threadID, Silent: true}
		if id := shortSessionID(strings.ToLower(threadID), idTail); addr.ValidID(id) {
			plan.AgentID = id
		} else {
			plan.Ignore = true
		}
		return plan, nil
	}
	plan := HookPlan{
		Event:      req.Event,
		ThreadID:   threadID,
		KeepStored: req.Event == "session-start" && req.Store,
		Configure:  func(agent *store.Agent) error { return c.start(agent, in) },
		Process:    os.Getppid(),
	}
	if id := shortSessionID(strings.ToLower(threadID), idTail); addr.ValidID(id) {
		plan.AgentID = id
	}
	switch {
	case req.Event == "interrupt":
		// An interrupted turn never reaches Stop and Codex parks a queued
		// message until the human types again, so the turn is over but the
		// session is not pushable: keep it busy and let its next Stop hand over.
		plan.Event = "turn-end"
		plan.TurnEnd = TurnEndBusy
	case req.Event == "turn-end" && req.Hold:
		plan.TurnEnd = TurnEndHold
		plan.Response = blockHandover
	case req.Event == "session-end":
		plan.Event = "session-end"
		plan.Silent = true
		if threadID == "" {
			plan.Ignore = true
		}
	}
	return plan, nil
}

func (c *Codex) start(agent *store.Agent, in codexHookInput) error {
	if in.CWD != "" {
		agent.CWD = in.CWD
		agent.Name = store.DeriveName(in.CWD)
	}
	if endpoint := strings.TrimSpace(in.SessionID); endpoint != "" {
		agent.Endpoint = endpoint
	}
	if in.Model != "" {
		agent.Model = in.Model
	}
	if pid := os.Getppid(); pid > 0 {
		agent.PID = pid
	}
	agent.State = store.AgentIdle
	agent.StateTS = envelope.FormatTime(time.Now())
	return nil
}

// Push queues a message into an idle Codex thread. Codex accepts the message
// for a thread nobody is watching and parks it, so delivery is not proved: the
// delivery layer's liveness and idle checks keep that from being reported as a
// hand-over.
func (c *Codex) Push(agent store.Agent, msg Outgoing) error {
	if strings.TrimSpace(agent.Endpoint) == "" {
		return errors.New("codex: the session recorded no thread id to queue into; waiting for its next turn to end")
	}
	path, err := exec.LookPath("codex")
	if err != nil {
		return fmt.Errorf("codex is not on PATH: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "queue", "--thread", agent.Endpoint, "--message", msg.Text)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if detail := strings.TrimSpace(string(out)); detail != "" {
			return fmt.Errorf("codex queue: %w: %s", err, detail)
		}
		return fmt.Errorf("codex queue: %w", err)
	}
	return nil
}

// Check reports whether this machine can receive messages in Codex: the release
// carries the hooks and `codex queue`, and recado's hooks are installed and
// current. It also names the one-time trust review: Codex runs none of the
// entries until the user trusts them, and it records that trust per hook
// definition hash in its own config, which recado cannot read back, so the
// reminder is unconditional rather than tied to a trust state recado might get
// wrong.
func (c *Codex) Check() error {
	path, err := exec.LookPath("codex")
	if err != nil {
		return fmt.Errorf("codex is not on PATH: %w", err)
	}
	out, err := exec.Command(path, "--version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("codex --version: %w: %s", err, strings.TrimSpace(string(out)))
	}
	version := codexVersion(string(out))
	if version == "" {
		return fmt.Errorf("codex --version printed %q, want %q", strings.TrimSpace(string(out)), "codex-cli <version>")
	}
	if !versionAtLeast(version, minCodexVersion) {
		return fmt.Errorf("codex %s is older than %s, which first carries `codex queue` and the Interrupt hook", version, minCodexVersion)
	}
	if !versionAtLeast(provenCodexVersion, version) {
		return fmt.Errorf("codex %s is newer than %s, the newest release recado's push is proven on; queueing does not prove delivery, so the message may be parked for a session nobody watches", version, provenCodexVersion)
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
		return fmt.Errorf("%s: recado's hooks are %s; run recado skill setup, then trust them once in Codex (/hooks): untrusted hooks do not run", hooks.Path, state)
	}
	return fmt.Errorf("%s: recado's hooks are current; trust them once in Codex (/hooks) if you have not: Codex runs no hook it has not reviewed", hooks.Path)
}

func (c *Codex) homeDir() (string, error) {
	if c.Home != "" {
		return c.Home, nil
	}
	if dir, ok := LookupEnv(os.Environ(), "CODEX_HOME"); ok {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func codexVersion(out string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(out), "codex-cli ")
	if !ok {
		return ""
	}
	if fields := strings.Fields(rest); len(fields) > 0 {
		return fields[0]
	}
	return ""
}
