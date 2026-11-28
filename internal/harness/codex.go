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

// codexTimeout bounds how long a push may wait on `codex queue`: a wedged CLI
// must not hang the sender, and a failed push leaves the message stored for the
// Stop hook.
const codexTimeout = 5 * time.Second

const (
	// minCodexVersion is the first release with the Interrupt hook recado
	// installs, and with `codex queue`, which is how recado pushes.
	minCodexVersion = "0.150.0"
	// provenCodexVersion is the newest release pushes are proven on. Queueing
	// to a thread with no live client still exits 0, so an unproven release is
	// reported rather than trusted.
	provenCodexVersion = "0.160.1"
	// codexHookCommandPrefix starts every hook command recado installs in
	// Codex's hooks file, so setup, status and remove recognise their own.
	codexHookCommandPrefix = "recado hook codex"
)

// Codex is the Codex CLI adapter. Its lifecycle hooks register the session,
// mark turns busy and idle, and hand waiting messages back through Stop's
// block decision. An idle session accepts a message through `codex queue`,
// which needs the thread's full session id: Codex rejects the short id, so the
// session-start hook records the UUID as the push endpoint.
type Codex struct {
	// Home is the Codex home, the directory $CODEX_HOME names; empty means the
	// variable, then ~/.codex.
	Home string
}

func (c *Codex) Name() string { return "codex" }

// Detect reports the agent id when recado runs inside a Codex session. Codex
// exports the thread id to every shell command it spawns, so no session env
// file is needed; hooks get no such variable and read their session id from
// stdin instead.
func (c *Codex) Detect(env []string) (string, bool) {
	threadID, ok := lookupEnv(env, "CODEX_THREAD_ID")
	if !ok {
		threadID, ok = lookupEnv(env, "CODEX_SESSION_ID")
	}
	if !ok {
		return "", false
	}
	id := codexShortID(threadID)
	if !addr.ValidID(id) {
		return "", false
	}
	return id, true
}

// QueuesWhileBusy reports Codex's limit: a queued message becomes a new turn
// once the running one ends, so recado pushes only while idle and lets Stop
// hand over messages that arrived mid-turn.
func (c *Codex) QueuesWhileBusy() bool { return false }

// SingleSession reports that a process of this harness runs one session. Codex
// runs them all: hooks are spawned by the shared `codex app-server`, so every
// session's hook records the same parent pid, and a new session id supersedes
// nothing.
func (c *Codex) SingleSession() bool { return false }

// FailOpen reports that a broken hook must not block the user's Codex session.
func (c *Codex) FailOpen() bool { return true }

// Shims is empty: Codex is installed by merging hook entries into its hooks
// file. See HookSettings.
func (c *Codex) Shims() []Shim { return nil }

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
			// session-start registers the agent and pushes any backlog, and
			// --store keeps what it cannot push for the Stop hook: a session
			// start has no channel to hand a message back to the agent.
			{Event: "SessionStart", Command: codexHookCommandPrefix + " session-start --store"},
			{Event: "UserPromptSubmit", Command: codexHookCommandPrefix + " turn-start"},
			// turn-end runs while the turn is still running, so --hold claims
			// the pending messages and prints them as the decision that starts
			// the next turn instead of pushing into the running one.
			{Event: "Stop", Command: codexHookCommandPrefix + " turn-end --hold"},
			// Stop never runs on an interrupted turn, so without this entry the
			// turn would stay busy and no message would reach the session until
			// a later turn ended.
			{Event: "Interrupt", Command: codexHookCommandPrefix + " interrupt"},
		},
	}, nil
}

type codexHookInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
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

	plan := HookPlan{
		Event:       req.Event,
		KeepPending: req.Event == "session-start" && req.Store,
		Configure:   func(agent *store.Agent) error { return c.start(agent, in) },
	}
	if id := codexShortID(in.SessionID); addr.ValidID(id) {
		plan.AgentID = id
	}
	switch {
	case req.Event == "interrupt":
		// An interrupted turn never reaches Stop and Codex parks a queued
		// message until the human types again, so the turn is over but the
		// session is not pushable: keep it busy and let its next Stop hand over.
		plan.Event = "turn-end"
		plan.StayBusy = true
	case req.Event == "turn-end" && req.Hold:
		plan.HoldTurn = true
		plan.WriteResponse = writeCodexStop
	}
	return plan, nil
}

// writeCodexStop hands waiting messages back as the prompt for a new turn.
// With nothing waiting it leaves the Stop hook silent, which ends the turn.
func writeCodexStop(w io.Writer, _ []store.Message, pending []store.Message, _ bool) error {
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

// start records what only the session-start hook can see: the thread id a push
// queues into, the workspace Codex reports, and the app-server pid liveness
// follows. Codex spawns hooks from one `codex app-server` per $CODEX_HOME, so
// the hook's parent is that app-server: Live() answers "the shared app-server
// runs" for every session, and delivery never depends on it, because queueing
// into a thread with no client makes the app-server resume it. It also records
// the fresh session idle, so a message sent to it is pushed at once instead of
// waiting for a first turn to end.
func (c *Codex) start(agent *store.Agent, in codexHookInput) error {
	if in.CWD != "" {
		agent.CWD = in.CWD
		agent.Name = store.DeriveName(in.CWD)
	}
	if endpoint := strings.TrimSpace(in.SessionID); endpoint != "" {
		agent.Endpoint = endpoint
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

// homeDir is the Codex home: the explicit one, then $CODEX_HOME, then ~/.codex.
func (c *Codex) homeDir() (string, error) {
	if c.Home != "" {
		return c.Home, nil
	}
	if dir, ok := lookupEnv(os.Environ(), "CODEX_HOME"); ok {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// codexVersion strips the prefix `codex --version` prints, so the rest parses
// as a plain version.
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

// codexShortID turns a Codex thread id into the 8-character id people type as a
// recipient. Codex session ids are UUIDv7, whose first 48 bits are a timestamp,
// so sessions started in the same minute share a prefix and only the random
// tail tells them apart: the id is the tail, never the head.
func codexShortID(raw string) string {
	id := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
	if len(id) > 8 {
		id = id[len(id)-8:]
	}
	return id
}
