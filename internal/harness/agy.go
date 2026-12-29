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

const agyTimeout = 5 * time.Second

const agyHookCommandPrefix = "recado hook agy"

// Agy is the Antigravity CLI (agy) adapter. Its lifecycle hooks register the
// session, mark turns busy/idle, and hand waiting messages back through Stop's
// continue decision. Because agy never passes its language-server address or
// CSRF token to hooks, non-hook recado CLI commands capture them passively via
// SessionEndpoint; once captured, Push wakes an idle session with
// `agentapi send-message`.
type Agy struct {
	// Home is where the user's .gemini lives; empty means the real home.
	Home string
	// AgentAPI overrides the agentapi executable (tests).
	AgentAPI  string
	hookModel string
}

func (a *Agy) Name() string { return "agy" }

// SessionID reports the agent id from the conversation id Antigravity exports
// to every shell command and hook it spawns, so no session env file is needed.
func (a *Agy) SessionID(env []string) (string, bool) {
	convID, ok := LookupEnv(env, "ANTIGRAVITY_CONVERSATION_ID")
	if !ok {
		return "", false
	}
	id := shortSessionID(strings.TrimSpace(convID), idHead)
	if !addr.ValidID(id) {
		return "", false
	}
	return id, true
}

// SessionVars returns the variables Antigravity exports to every command it
// spawns.
func (a *Agy) SessionVars() []string {
	return []string{"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_LS_ADDRESS", "ANTIGRAVITY_CSRF_TOKEN"}
}

// SessionEndpoint extracts the Antigravity language-server endpoint and CSRF
// token from a tool command's environment. Lifecycle hooks never receive these
// variables, so non-hook CLI commands capture them passively to arm idle push.
// Both ANTIGRAVITY_LS_ADDRESS and ANTIGRAVITY_CSRF_TOKEN are required: without
// a token, agentapi always fails with "missing CSRF token".
func (a *Agy) SessionEndpoint(env []string) (endpoint, token string, ok bool) {
	lsAddr, ok := LookupEnv(env, "ANTIGRAVITY_LS_ADDRESS")
	if !ok {
		return "", "", false
	}
	lsAddr = strings.TrimSpace(lsAddr)
	if lsAddr == "" {
		return "", "", false
	}
	token, ok = LookupEnv(env, "ANTIGRAVITY_CSRF_TOKEN")
	if !ok {
		return "", "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", false
	}
	convID, ok := LookupEnv(env, "ANTIGRAVITY_CONVERSATION_ID")
	if !ok {
		return "", "", false
	}
	convID = strings.TrimSpace(convID)
	if !addr.ValidID(shortSessionID(convID, idHead)) {
		return "", "", false
	}
	return lsAddr + "/" + convID, token, true
}

// MayReplaceEndpoint reports whether a captured endpoint names the same
// Antigravity conversation as the stored one.
func (a *Agy) MayReplaceEndpoint(stored, captured string) bool {
	_, storedConv, hasStored := strings.Cut(stored, "/")
	_, capturedConv, _ := strings.Cut(captured, "/")
	return !hasStored || storedConv == "" || storedConv == capturedConv
}

// QueuesWhileBusy reports Antigravity's limit: `agentapi send-message` delivers
// at the next model invocation inside a running turn, so recado pushes only
// while idle and lets Stop hand over messages that arrived mid-turn.
func (a *Agy) QueuesWhileBusy() bool { return false }

// ResumesOnBackgroundExit is false: Antigravity is not known to start a turn when a
// background command ends.
func (a *Agy) ResumesOnBackgroundExit() bool { return false }

// SingleSession reports false: one Antigravity language-server process can host
// multiple conversations (such as built-in subagents or side questions), so a
// session start must not retire other ids sharing its PID.
func (a *Agy) SingleSession() bool { return false }

// FailOpen reports that a broken hook must not block the user's Antigravity
// session.
func (a *Agy) FailOpen() bool { return true }

// MatchesProcess reports whether command runs an Antigravity process.
func (a *Agy) MatchesProcess(command string) bool { return isAgyProcess(command) }

// Shims is empty: Antigravity is installed by merging a "recado" section into
// ~/.gemini/config/hooks.json. See HookSettings.
func (a *Agy) Shims() ([]Shim, error) { return nil, nil }

// HookSettings is the hook configuration `recado skill setup` merges into
// ~/.gemini/config/hooks.json.
func (a *Agy) HookSettings() (skill.Hooks, error) {
	home, err := a.homeDir()
	if err != nil {
		return skill.Hooks{}, err
	}
	return skill.Hooks{
		Path:    filepath.Join(home, ".gemini", "config", "hooks.json"),
		Prefix:  agyHookCommandPrefix,
		Section: "recado",
		Flat:    true,
		Entries: []skill.HookEntry{
			{Event: "SessionStart", Command: agyHookCommandPrefix + " session-start --store"},
			{Event: "PreInvocation", Command: agyHookCommandPrefix + " turn-start"},
			{Event: "Stop", Command: agyHookCommandPrefix + " turn-end --hold"},
		},
	}, nil
}

type agyHookInput struct {
	ConversationID    string `json:"conversationId"`
	CWD               string `json:"cwd"`
	TerminationReason string `json:"terminationReason"`
	ModelName         string `json:"modelName"`
}

// HookModel returns the modelName from the last PrepareHook input so runHook
// can record a switch on the turn hooks Antigravity sends next.
func (a *Agy) HookModel() string { return a.hookModel }

// PrepareHook owns Antigravity's camelCase hook input, session configuration,
// delivery policy and JSON stdout contract (every Antigravity hook must print a
// JSON object on stdout).
func (a *Agy) PrepareHook(req HookRequest) (HookPlan, error) {
	input, err := io.ReadAll(req.Input)
	if err != nil {
		return HookPlan{}, err
	}
	var in agyHookInput
	_ = json.Unmarshal(input, &in)
	a.hookModel = strings.TrimSpace(in.ModelName)

	pid := agyPID()
	plan := HookPlan{
		Event:      req.Event,
		KeepStored: req.Event == "session-start" && req.Store,
		Configure:  func(agent *store.Agent) error { return a.start(agent, in, pid) },
		// Antigravity answers every hook with a JSON object and Stop
		// continues the turn with the waiting messages.
		Response: HookResponse{StopDecision: "continue", NonStop: "{}", EmptyStop: "{}"},
		Process:  pid,
	}
	if id := shortSessionID(strings.TrimSpace(in.ConversationID), idHead); addr.ValidID(id) {
		plan.AgentID = id
	}
	if req.Event == "turn-end" {
		if in.TerminationReason == "USER_CANCELED" {
			plan.TurnEnd = TurnEndIdle
		} else if req.Hold {
			plan.TurnEnd = TurnEndHold
		}
	}
	return plan, nil
}

// Antigravity hooks run with PWD set to the hooks.json directory, so in.CWD is
// the only workspace signal. When --add-dir is used, agy sorts workspacePaths
// and places the sorted-first path in in.CWD rather than the launch directory.
//
// Antigravity never passes ANTIGRAVITY_LS_ADDRESS or ANTIGRAVITY_CSRF_TOKEN to
// lifecycle hooks; any values present in hook env were inherited from a parent
// agy session's run_command and point at that parent's language server. Leave
// Endpoint and Token empty here; non-hook recado commands capture them via
// SessionEndpoint.
func (a *Agy) start(agent *store.Agent, in agyHookInput, pid int) error {
	if in.CWD != "" {
		agent.CWD = in.CWD
		agent.Name = store.DeriveName(in.CWD)
	}
	if in.ModelName != "" {
		agent.Model = in.ModelName
	}
	if pid > 0 {
		agent.PID = pid
	}
	agent.Endpoint, agent.Token = "", ""
	agent.State = store.AgentIdle
	agent.StateTS = envelope.FormatTime(time.Now())
	return nil
}

// Push wakes an idle Antigravity conversation by calling `agentapi
// send-message` against the session's recorded language server.
func (a *Agy) Push(agent store.Agent, msg Outgoing) error {
	lsAddr, convID, ok := strings.Cut(agent.Endpoint, "/")
	if !ok || lsAddr == "" || convID == "" {
		return errors.New("agy: no language server endpoint captured yet; waiting for a recado command or the session's next turn")
	}
	exe, prefixArgs, err := a.agentAPICommand()
	if err != nil {
		return err
	}
	args := append(prefixArgs, "send-message", "--title", "recado", convID, msg.Text)
	ctx, cancel := context.WithTimeout(context.Background(), agyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = withAgyEnv(os.Environ(), lsAddr, agent.Token)
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("agy: agentapi send-message: %w: %s", err, detail)
		}
		return fmt.Errorf("agy: agentapi send-message: %w", err)
	}
	// agentapi prints a JSON object with a non-empty "error" field on RPC
	// failures even when the process exits 0.
	var resp struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(out, &resp) == nil && resp.Error != "" {
		return fmt.Errorf("agy: agentapi send-message: %s", resp.Error)
	}
	return nil
}

// Check reports whether this machine can receive messages in Antigravity: `agy`
// is on PATH and recado's hooks are installed and current.
func (a *Agy) Check() error {
	path, err := exec.LookPath("agy")
	if err != nil {
		return fmt.Errorf("agy is not on PATH: %w", err)
	}
	if _, err := exec.Command(path, "--version").Output(); err != nil {
		return fmt.Errorf("agy --version: %w", err)
	}
	hooks, err := a.HookSettings()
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

func (a *Agy) homeDir() (string, error) {
	if a.Home != "" {
		return a.Home, nil
	}
	return os.UserHomeDir()
}

func (a *Agy) agentAPICommand() (string, []string, error) {
	if a.AgentAPI != "" {
		return a.AgentAPI, nil, nil
	}
	if path, err := exec.LookPath("agentapi"); err == nil {
		return path, nil, nil
	}
	if home, err := a.homeDir(); err == nil {
		candidate := filepath.Join(home, ".gemini", "antigravity-cli", "bin", "agentapi")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil, nil
		}
	}
	if path, err := exec.LookPath("agy"); err == nil {
		return path, []string{"agentapi"}, nil
	}
	return "", nil, errors.New("agy: agentapi is not on PATH")
}

func withAgyEnv(env []string, lsAddr, token string) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "ANTIGRAVITY_LS_ADDRESS=") || strings.HasPrefix(kv, "ANTIGRAVITY_CSRF_TOKEN=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "ANTIGRAVITY_LS_ADDRESS="+lsAddr)
	if token != "" {
		out = append(out, "ANTIGRAVITY_CSRF_TOKEN="+token)
	}
	return out
}

func agyPID() int {
	return agyAncestor(os.Getppid(), processTable())
}

func agyAncestor(start int, table map[int]process) int {
	return processAncestor(start, table, isAgyProcess)
}

func isAgyProcess(command string) bool {
	base := filepath.Base(strings.TrimSpace(command))
	return base == "antigravity" || base == "agy" || strings.HasPrefix(base, "antigravity-")
}
