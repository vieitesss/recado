package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

const foreignConvID = "1208f8ee-309e-4f0b-bf0c-6a0aa1262060"

func newForeignApp(t *testing.T) (*app, string) {
	t.Helper()
	for _, name := range []string{
		"ANTIGRAVITY_CONVERSATION_ID",
		"ANTIGRAVITY_LS_ADDRESS",
		"ANTIGRAVITY_CSRF_TOKEN",
		"CLAUDE_CODE_MESSAGING_SOCKET",
		"CLAUDE_CODE_MESSAGING_TOKEN",
		"CLAUDE_ENV_FILE",
		"CODEX_THREAD_ID",
		"CODEX_SESSION_ID",
		"RECADO_HARNESS",
		"RECADO_ADDR",
		"RECADO_MANAGER",
		"RECADO_PID",
		"RECADO_PI_REPORTS_READ",
		"RECADO_PI_SESSION_REASON",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	dir := t.TempDir()
	pushLog := filepath.Join(dir, "push.log")
	stub := filepath.Join(dir, "agentapi")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nprintf '{\"response\":{}}\\n'\n", pushLog)
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// Tests that do not pin a process chain see no harness ancestors, even when
	// the suite runs inside one.
	stubProcessChain(t)
	return &app{
		Root: filepath.Join(t.TempDir(), "state"),
		Harnesses: harness.Set{
			&harness.Pi{Home: home},
			&harness.Claude{Home: home},
			&harness.Agy{Home: home, AgentAPI: stub},
			&harness.Codex{Home: home},
		},
		Machines:   testMachines(t),
		startRelay: testRelayStarter,
	}, pushLog
}

// stubProcessChain makes the process table start with names nearest first, so
// identity detection sees a controlled ancestor chain.
func stubProcessChain(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	pid := os.Getppid()
	for i, name := range names {
		parent := pid - 1
		if i == len(names)-1 {
			parent = 1
		}
		fmt.Fprintf(&script, "echo %q\n", fmt.Sprintf("%d %d /usr/local/bin/%s", pid, parent, name))
		pid = parent
	}
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestForeignHarnessHookLeavesTheParentAgentAlone(t *testing.T) {
	a, pushLog := newForeignApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-manager")
	mustExec(t, a, "", "hook", "pi", "session-start")
	mustExec(t, a, "", "hook", "pi", "turn-start")
	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "pi-manager", "still there?"))[0])

	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-manager")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", foreignConvID)
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "localhost:64177")
	start := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/child-repo"}`, foreignConvID)
	mustExec(t, a, start, "hook", "agy", "session-start", "--store")
	mustExec(t, a, start, "hook", "agy", "turn-start")
	stop := fmt.Sprintf(`{"conversationId":%q,"terminationReason":"NO_TOOL_CALL"}`, foreignConvID)
	mustExec(t, a, stop, "hook", "agy", "turn-end", "--hold")

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.Lookup("1208f8ee")
	if err != nil {
		t.Fatalf("the agy session registered no agent of its own: %v", err)
	}
	if child.Harness != "agy" {
		t.Errorf("child harness = %q, want agy", child.Harness)
	}

	mgr, err := st.Lookup("pi-manager")
	if err != nil {
		t.Fatal(err)
	}
	if mgr.Harness != "pi" {
		t.Errorf("the agy hook rewrote the Pi agent's harness to %q", mgr.Harness)
	}
	if mgr.State != store.AgentBusy {
		t.Errorf("the agy hook rewrote the Pi agent's state to %q, want busy", mgr.State)
	}

	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Errorf("the Manager's message after the agy hooks = %q, want it still stored", got)
	}

	if data, err := os.ReadFile(pushLog); err == nil {
		t.Errorf("the agy hooks pushed through agentapi: %q", data)
	}
}

func TestForeignHarnessClaudeHookUsesItsOwnSessionID(t *testing.T) {
	a, _ := newForeignApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-manager")
	mustExec(t, a, "", "hook", "pi", "session-start")
	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "pi-manager", "still there?"))[0])

	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp/child-repo"}`
	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-manager")
	mustExec(t, a, input, "hook", "claude", "session-start")

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.Lookup("01a177db")
	if err != nil {
		t.Fatalf("the Claude Code session registered no agent of its own: %v", err)
	}
	if child.Harness != "claude" {
		t.Errorf("child harness = %q, want claude", child.Harness)
	}
	mgr, err := st.Lookup("pi-manager")
	if err != nil {
		t.Fatal(err)
	}
	if mgr.Harness != "pi" {
		t.Errorf("the claude hook rewrote the Pi agent's harness to %q", mgr.Harness)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Errorf("the Manager's message after the claude start = %q, want it still stored", got)
	}
}

func TestOnlyALauncherAddressOverridesTheHarnessSession(t *testing.T) {
	for _, c := range []struct{ marker, want, other string }{
		{"", "subagent-1", "1208f8ee"},
		// The pair was inherited from a parent session of the same harness.
		{"agy", "1208f8ee", "subagent-1"},
	} {
		t.Run("marker="+c.marker, func(t *testing.T) {
			a, _ := newForeignApp(t)
			t.Setenv("ANTIGRAVITY_CONVERSATION_ID", foreignConvID)
			t.Setenv("RECADO_HARNESS", c.marker)
			t.Setenv("RECADO_ADDR", "subagent-1")
			start := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/child-repo"}`, foreignConvID)
			mustExec(t, a, start, "hook", "agy", "session-start", "--store")
			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Lookup(c.want); err != nil {
				t.Errorf("%s was not registered: %v", c.want, err)
			}
			if _, err := st.Lookup(c.other); err == nil {
				t.Errorf("the hook registered %s over %s", c.other, c.want)
			}
		})
	}
}

// sourceEnvFile applies a Claude Code session env file as the shell commands of
// its session would.
func sourceEnvFile(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		name, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			t.Fatalf("session env line %q", line)
		}
		t.Setenv(name, value)
	}
}

func TestNestedClaudeSessionLeavesItsParentAlone(t *testing.T) {
	a, _ := newForeignApp(t)
	dir := t.TempDir()

	// Both sessions must keep the PID set below, also when a real claude
	// process is running these tests, so ps reports no ancestors.
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	t.Setenv("RECADO_ADDR", "boss")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", filepath.Join(dir, "parent.sock"))
	t.Setenv("CLAUDE_ENV_FILE", filepath.Join(dir, "parent.env"))
	parentInput := `{"session_id":"0a0a0a0a-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp/parent-repo"}`
	mustExec(t, a, parentInput, "hook", "claude", "session-start")
	mustExec(t, a, parentInput, "hook", "claude", "turn-start")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "boss", "still there?"))[0])
	status := mustExec(t, a, "", "status", short)
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	parent, err := st.Lookup("boss")
	if err != nil {
		t.Fatal(err)
	}

	// The nested session starts from one of the parent's shell commands, and
	// is gone by the time the parent looks again.
	sourceEnvFile(t, filepath.Join(dir, "parent.env"))
	t.Setenv("RECADO_PID", strconv.Itoa(deadPID))
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", filepath.Join(dir, "child.sock"))
	t.Setenv("CLAUDE_ENV_FILE", filepath.Join(dir, "child.env"))
	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp/child-repo"}`
	mustExec(t, a, input, "hook", "claude", "session-start")
	mustExec(t, a, input, "hook", "claude", "turn-start")
	mustExec(t, a, input, "hook", "claude", "turn-end", "--hold")

	after, err := st.Lookup("boss")
	if err != nil {
		t.Fatal(err)
	}
	if after != parent {
		t.Errorf("the parent's entry after the nested session = %+v, want %+v", after, parent)
	}
	if got := mustExec(t, a, "", "status", short); got != status {
		t.Errorf("the parent's message after the nested session = %q, want %q", got, status)
	}
	if _, err := st.Lookup("01a177db"); err != nil {
		t.Errorf("the nested session registered no agent of its own: %v", err)
	}
	sourceEnvFile(t, filepath.Join(dir, "child.env"))
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/01a177db" {
		t.Errorf("whoami in the nested session's commands = %q, want its own address", got)
	}
}

func TestLauncherNamedClaudeSessionKeepsItsName(t *testing.T) {
	a, _ := newForeignApp(t)
	envFile := filepath.Join(t.TempDir(), "session.env")
	t.Setenv("RECADO_ADDR", "boss")
	t.Setenv("CLAUDE_ENV_FILE", envFile)
	input := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp/repo"}`
	mustExec(t, a, input, "hook", "claude", "session-start")
	mustExec(t, a, input, "hook", "claude", "turn-start")
	mustExec(t, a, input, "hook", "claude", "turn-end", "--hold")

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Lookup("01a177db"); err == nil {
		t.Error("a hook registered the session id over the launcher's name")
	}
	sourceEnvFile(t, envFile)
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/boss" {
		t.Errorf("whoami in the session's commands = %q, want the launcher's name", got)
	}
}

func TestWhoamiPrefersAHarnessThatSeesTheSession(t *testing.T) {
	a, _ := newForeignApp(t)

	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-manager")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", foreignConvID)
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/1208f8ee" {
		t.Errorf("whoami inside a child agy = %q, want the conversation id", got)
	}

	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/pi-manager" {
		t.Errorf("whoami outside agy = %q, want the exported address", got)
	}

	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", foreignConvID)
	t.Setenv("RECADO_ADDR", "subagent-1")
	t.Setenv("RECADO_HARNESS", "")
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/subagent-1" {
		t.Errorf("whoami with launcher address and no marker = %q, want subagent-1", got)
	}
	t.Setenv("RECADO_HARNESS", "agy")
	if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/1208f8ee" {
		t.Errorf("whoami with launcher address and RECADO_HARNESS=agy = %q, want the agy session", got)
	}
}

func TestForeignMalformedAddrIsIgnored(t *testing.T) {
	for _, bad := range []string{"Nope!", "rpi/pi-manager"} {
		t.Run("addr="+bad, func(t *testing.T) {
			a, _ := newForeignApp(t)
			t.Setenv("RECADO_HARNESS", "pi")
			t.Setenv("RECADO_ADDR", bad)
			t.Setenv("ANTIGRAVITY_CONVERSATION_ID", foreignConvID)

			if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/1208f8ee" {
				t.Errorf("whoami = %q, want recado://local/1208f8ee", got)
			}

			start := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/child-repo"}`, foreignConvID)
			mustExec(t, a, start, "hook", "agy", "session-start", "--store")

			claudeStart := `{"session_id":"01a177db-2b83-77ac-9faa-a97df881c9ee","cwd":"/tmp/child-repo"}`
			mustExec(t, a, claudeStart, "hook", "claude", "session-start")

			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			for id, wantHarness := range map[string]string{"1208f8ee": "agy", "01a177db": "claude"} {
				got, err := st.Lookup(id)
				if err != nil {
					t.Fatalf("Lookup(%q) = %v", id, err)
				}
				if got.Harness != wantHarness {
					t.Errorf("%s harness = %q, want %q", id, got.Harness, wantHarness)
				}
			}
		})
	}
}

func TestNestedCodexHookLeavesItsParentAlone(t *testing.T) {
	parentThread := "01a22336-0000-7000-8000-969a76713fa4"
	childThread := "01a2234a-0000-7000-8000-0000abcdef12"
	const childID = "abcdef12"

	for _, codexVar := range []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID"} {
		t.Run(codexVar, func(t *testing.T) {
			a, _ := newForeignApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

			// The parent is a Codex session a launcher named with RECADO_ADDR.
			t.Setenv("RECADO_ADDR", "boss")
			t.Setenv("RECADO_MANAGER", "recado://local/manager")
			parentInput := fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/parent-repo"}`, parentThread)
			mustExec(t, a, parentInput, "hook", "codex", "session-start", "--store")
			mustExec(t, a, parentInput, "hook", "codex", "turn-start")
			t.Setenv("RECADO_HARNESS", "")
			t.Setenv("RECADO_ADDR", "asker")
			t.Setenv("RECADO_MANAGER", "")
			short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "boss", "still there?"))[0])
			status := mustExec(t, a, "", "status", short)

			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			parent, err := st.Lookup("boss")
			if err != nil {
				t.Fatal(err)
			}
			if parent.LaunchedBy != "recado://local/manager" {
				t.Fatalf("launched parent created_by = %q, want the manager", parent.LaunchedBy)
			}

			// The nested Codex inherits the parent's pair and the parent's Codex
			// variable, while its hook payload carries its own session id.
			t.Setenv("RECADO_ADDR", "boss")
			t.Setenv("RECADO_MANAGER", "recado://local/manager")
			t.Setenv(codexVar, parentThread)
			childInput := fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/child-repo"}`, childThread)
			mustExec(t, a, childInput, "hook", "codex", "session-start", "--store")
			mustExec(t, a, childInput, "hook", "codex", "turn-start")
			mustExec(t, a, childInput, "hook", "codex", "turn-end", "--hold")

			after, err := st.Lookup("boss")
			if err != nil {
				t.Fatal(err)
			}
			if after != parent {
				t.Errorf("the parent's entry after the nested session = %+v, want %+v", after, parent)
			}
			if got := mustExec(t, a, "", "status", short); got != status {
				t.Errorf("the parent's message after the nested session = %q, want %q", got, status)
			}
			child, err := st.Lookup(childID)
			if err != nil {
				t.Fatalf("the nested Codex registered no agent of its own: %v", err)
			}
			if child.Harness != "codex" {
				t.Errorf("child harness = %q, want codex", child.Harness)
			}
			if child.LaunchedBy != "" {
				t.Errorf("nested launched_by = %q, want none", child.LaunchedBy)
			}
		})
	}
}

func TestNestedWhoamiUsesTheInnermostHarness(t *testing.T) {
	const claudeID = "01a177db"
	const codexThread = "01a22336-0000-7000-8000-969a76713fa4"
	const codexID = "76713fa4"

	for _, tc := range []struct {
		name  string
		chain []string
		want  string
	}{
		{"Claude nested in Codex answers Claude", []string{"claude", "codex"}, claudeID},
		{"Codex nested in Claude answers Codex", []string{"codex", "claude"}, codexID},
		{"Codex nested in Claude as node answers Codex", []string{"sh", "node", "claude"}, codexID},
		{"Codex nested in Claude as a versioned binary answers Codex", []string{"sh", "codex-0.1", "claude"}, codexID},
		{"no harness in the chain keeps today's answer", nil, codexID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newForeignApp(t)
			t.Setenv("RECADO_HARNESS", "claude")
			t.Setenv("RECADO_ADDR", claudeID)
			t.Setenv("CODEX_THREAD_ID", codexThread)
			t.Setenv("CODEX_SESSION_ID", codexThread)
			stubProcessChain(t, tc.chain...)
			if got := strings.TrimSpace(mustExec(t, a, "", "whoami")); got != "recado://local/"+tc.want {
				t.Errorf("whoami = %q, want recado://local/%s", got, tc.want)
			}
		})
	}
}

func TestWhitespaceCodexVariablesAreNotNestedCodex(t *testing.T) {
	for _, codexVar := range []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID"} {
		t.Run(codexVar, func(t *testing.T) {
			a, _ := newForeignApp(t)
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			t.Setenv("RECADO_ADDR", "launched-sub")
			t.Setenv("RECADO_MANAGER", "recado://local/mgr")
			t.Setenv(codexVar, "   ")

			mustExec(t, a, `{"session_id":"payload-1234"}`, "hook", "agy", "session-start")

			st, err := a.store()
			if err != nil {
				t.Fatal(err)
			}
			got, err := st.Lookup("launched-sub")
			if err != nil {
				t.Fatalf("the agy hook registered no launched-sub agent: %v", err)
			}
			if got.LaunchedBy != "recado://local/mgr" {
				t.Errorf("launched_by = %q, want recado://local/mgr", got.LaunchedBy)
			}
		})
	}
}

func TestHookRefusesAnotherHarnessLiveAgent(t *testing.T) {
	a, _ := newForeignApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "hook", "pi", "session-start")
	mustExec(t, a, "", "hook", "pi", "turn-start")
	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_ADDR", "asker")
	short := strings.TrimSpace(strings.Fields(mustExec(t, a, "", "ask", "worker", "waiting"))[0])

	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_ADDR", "worker")
	for _, args := range [][]string{
		{"session-start"},
		{"turn-start"},
		{"turn-end", "--hold"},
	} {
		ev := args[0]
		_, err := exec(t, a, "", append([]string{"hook", "claude"}, args...)...)
		if code := exitCode(err); code != 1 {
			t.Fatalf("a %s hook for another harness's live agent: exit %d, want 1 (err %v)", ev, code, err)
		}
		if err == nil || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "pi") {
			t.Errorf("the %s failure = %v, want a notice naming the agent and the harness that owns it", ev, err)
		}
	}

	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if mgr.Harness != "pi" || mgr.State != store.AgentBusy {
		t.Errorf("after the refused hooks, the agent = %+v; want it still a busy Pi session", mgr)
	}
	if got := strings.TrimSpace(mustExec(t, a, "", "status", short)); got != short+" stored" {
		t.Errorf("after the refused hooks, status = %q; want the message still stored", got)
	}

	mgr.PID = deadPID
	if err := st.Register(mgr); err != nil {
		t.Fatal(err)
	}
	mustExec(t, a, "", "hook", "claude", "session-start")
	mgr, err = st.Lookup("worker")
	if err != nil {
		t.Fatal(err)
	}
	if mgr.Harness != "claude" {
		t.Errorf("harness after the Pi session left = %q, want claude", mgr.Harness)
	}
}
