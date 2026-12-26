package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

func queueMessage(t *testing.T, a *app, id, body string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local("asker"), addr.Local(id), envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(id, env, true); err != nil {
		t.Fatal(err)
	}
	return env
}

func messageState(t *testing.T, a *app, id string, env envelope.Envelope) store.MessageState {
	t.Helper()
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.Resolve(id, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	return msg.State
}

func lookedUpAgent(t *testing.T, a *app, id string) store.Agent {
	t.Helper()
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func TestClaudeFailedSessionStartLeavesQueuedMessageForNewProcessTurn(t *testing.T) {
	a := newClaudeApp(t)
	stubProcessChain(t, "claude")
	t.Setenv("RECADO_PID", "")
	t.Setenv("RECADO_ADDR", "")

	const id = "01a177db"
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	oldStart := time.Now().UTC().Add(-time.Hour)
	if err := st.Register(store.Agent{
		ID:         id,
		Harness:    "claude",
		PID:        deadPID,
		Endpoint:   "old.sock",
		Token:      "old-token",
		CWD:        "/old-repo",
		Name:       "old-name",
		Model:      "old-model",
		LaunchedBy: "recado://local/manager",
		Started:    oldStart,
		State:      store.AgentBusy,
	}); err != nil {
		t.Fatal(err)
	}
	queued := queueMessage(t, a, id, "queued for the old process")

	newSock := listenDrainingInbox(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", newSock)
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "new-token")
	t.Setenv("CLAUDE_ENV_FILE", t.TempDir())
	start := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"startup"}`
	if _, err := exec(t, a, start, "hook", "claude", "session-start", "--store"); err == nil {
		t.Fatal("session-start succeeded with an unwritable env file")
	}
	if got := lookedUpAgent(t, a, id); got.PID != deadPID {
		t.Fatalf("after the failed session start pid = %d, want the old %d", got.PID, deadPID)
	}
	if got := messageState(t, a, id, queued); got != store.StateQueued {
		t.Fatalf("after the failed session start message = %q, want queued", got)
	}

	t.Setenv("CLAUDE_ENV_FILE", "")
	prompt := `{` + claudeSession + `,"hook_event_name":"UserPromptSubmit","prompt":"something else"}`
	mustExec(t, a, prompt, "hook", "claude", "turn-start")

	got := lookedUpAgent(t, a, id)
	if got.PID != os.Getppid() {
		t.Errorf("pid after turn-start = %d, want %d", got.PID, os.Getppid())
	}
	if got.ProcStart == "" {
		t.Error("turn-start recorded no process start")
	}
	if got.Endpoint != newSock || got.Token != "new-token" {
		t.Errorf("endpoint/token = %q/%q, want %q/new-token", got.Endpoint, got.Token, newSock)
	}
	if !got.Started.After(oldStart) {
		t.Errorf("started = %s, want after %s", got.Started, oldStart)
	}
	if got.Model != "" {
		t.Errorf("model after restart = %q, want empty", got.Model)
	}
	if got.Name == "old-name" {
		t.Errorf("name after restart = %q, want the new session's name", got.Name)
	}
	if got.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by = %q, want the creator kept", got.LaunchedBy)
	}
	if got.State != store.AgentBusy {
		t.Errorf("state after turn-start = %q, want busy", got.State)
	}
	if state := messageState(t, a, id, queued); state != store.StateStored {
		t.Fatalf("message after repair turn-start = %q, want stored for the stop hook", state)
	}

	stop := `{` + claudeSession + `,"hook_event_name":"Stop"}`
	decision := decode[stopDecision](t, mustExec(t, a, stop, "hook", "claude", "turn-end", "--hold"))
	if decision.Decision != "block" || !strings.Contains(decision.Reason, "queued for the old process") {
		t.Fatalf("stop decision = %+v, want the queued message handed over", decision)
	}
	if state := messageState(t, a, id, queued); state != store.StateRead {
		t.Errorf("message after the later turn = %q, want read", state)
	}
}

func TestLateTurnStartOfReplacedProcessLeavesNewMessagesQueued(t *testing.T) {
	a, _ := newForeignApp(t)
	newSock, newTexts := listenPi(t)
	newPID, oldPID := startProcess(t), startProcess(t)
	as := func(addr string, pid int) {
		t.Setenv("RECADO_HARNESS", "pi")
		t.Setenv("RECADO_ADDR", addr)
		t.Setenv("RECADO_PID", fmt.Sprintf("%d", pid))
	}

	as("pi-worker", newPID)
	mustExec(t, a, "", "hook", "pi", "session-start", "--json", "--endpoint", newSock)
	as("asker", 0)
	mustExec(t, a, "", "send", "pi-worker", "for the new process")
	if got := taken(newTexts); len(got) != 1 {
		t.Fatalf("the new process received %v, want the queued message", got)
	}
	before := lookedUpAgent(t, a, "pi-worker")
	// The message was delivered to the new socket and claimed queued.
	queued := lookedUpMessages(t, a, "pi-worker")
	if len(queued) != 1 || queued[0].State != store.StateQueued {
		t.Fatalf("messages before the late hook = %+v, want one queued", queued)
	}

	as("pi-worker", oldPID)
	out := strings.TrimSpace(mustExec(t, a, "", "hook", "pi", "turn-start", "--json", "--endpoint", "/tmp/old.sock"))
	decoded := decode[struct {
		Pushed  []string `json:"pushed"`
		Pending []any    `json:"pending"`
	}](t, out)
	if len(decoded.Pushed) != 0 || len(decoded.Pending) != 0 {
		t.Errorf("late turn-start printed %+v, want nothing to hand over", decoded)
	}
	after := lookedUpAgent(t, a, "pi-worker")
	if after != before {
		t.Errorf("late turn-start changed the entry:\n got %+v\nwant %+v", after, before)
	}
	if msgs := lookedUpMessages(t, a, "pi-worker"); len(msgs) != 1 || msgs[0].State != store.StateQueued {
		t.Errorf("late turn-start changed the message to %+v, want queued", msgs)
	}

	out = strings.TrimSpace(mustExec(t, a, "", "hook", "pi", "turn-end", "--hold", "--endpoint", "/tmp/old.sock"))
	if out != "" {
		t.Errorf("late turn-end printed %q, want nothing to hand over", out)
	}
	if after := lookedUpAgent(t, a, "pi-worker"); after != before {
		t.Errorf("late turn-end changed the entry:\n got %+v\nwant %+v", after, before)
	}
	if msgs := lookedUpMessages(t, a, "pi-worker"); len(msgs) != 1 || msgs[0].State != store.StateQueued {
		t.Errorf("late turn-end changed the message to %+v, want queued", msgs)
	}
}

func lookedUpMessages(t *testing.T, a *app, id string) []store.Message {
	t.Helper()
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Messages(id)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func TestPiTurnStartRepairsADeadProcessWithTheTurnEndpoint(t *testing.T) {
	a, _ := newForeignApp(t)
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID:       "pi-worker",
		Harness:  "pi",
		PID:      deadPID,
		Endpoint: "/tmp/old.sock",
		State:    store.AgentBusy,
	}); err != nil {
		t.Fatal(err)
	}
	queued := queueMessage(t, a, "pi-worker", "queued before the repair")
	newPID := startProcess(t)
	const newSock = "/tmp/new.sock"
	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_ADDR", "pi-worker")
	t.Setenv("RECADO_PID", fmt.Sprintf("%d", newPID))
	out := strings.TrimSpace(mustExec(t, a, "", "hook", "pi", "turn-start", "--json", "--endpoint", newSock))
	if decoded := decode[struct {
		Pushed  []string `json:"pushed"`
		Pending []any    `json:"pending"`
	}](t, out); len(decoded.Pushed) != 0 || len(decoded.Pending) != 0 {
		t.Errorf("repair turn-start printed %+v, want nothing yet", decoded)
	}
	got := lookedUpAgent(t, a, "pi-worker")
	if got.PID != newPID || got.Endpoint != newSock || got.ProcStart == "" {
		t.Errorf("entry = pid %d endpoint %q procstart %q, want pid %d endpoint %q with a process start",
			got.PID, got.Endpoint, got.ProcStart, newPID, newSock)
	}
	if got.State != store.AgentBusy {
		t.Errorf("state = %q, want busy", got.State)
	}
	if state := messageState(t, a, "pi-worker", queued); state != store.StateStored {
		t.Fatalf("message after repair = %q, want stored", state)
	}

	decision := decode[stopDecision](t, mustExec(t, a, "", "hook", "pi", "turn-end", "--hold", "--endpoint", newSock))
	if decision.Decision != "block" || !strings.Contains(decision.Reason, "queued before the repair") {
		t.Fatalf("turn-end decision = %+v, want the queued message handed over", decision)
	}
	if state := messageState(t, a, "pi-worker", queued); state != store.StateRead {
		t.Errorf("message after the hand-over = %q, want read", state)
	}
}

func TestCodexTurnStartRepairsWithItsInputEndpoint(t *testing.T) {
	a, _ := newForeignApp(t)
	const thread = "01a22336-0000-7000-8000-969a76713fa4"
	const id = "76713fa4"
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID:       id,
		Harness:  "codex",
		PID:      deadPID,
		Endpoint: "old-thread",
		CWD:      "/old-codex",
		Name:     "old-codex",
		Model:    "old-model",
		State:    store.AgentBusy,
	}); err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/codex-repo"}`, thread)
	mustExec(t, a, input, "hook", "codex", "turn-start")
	got := lookedUpAgent(t, a, id)
	if got.PID != os.Getppid() {
		t.Errorf("pid = %d, want %d", got.PID, os.Getppid())
	}
	if got.Endpoint != thread {
		t.Errorf("endpoint = %q, want the new thread %q", got.Endpoint, thread)
	}
	if got.CWD != "/tmp/codex-repo" || got.Name != store.DeriveName("/tmp/codex-repo") {
		t.Errorf("cwd/name = %q/%q, want /tmp/codex-repo/%q", got.CWD, got.Name, store.DeriveName("/tmp/codex-repo"))
	}
	if got.Model != "" {
		t.Errorf("model = %q, want empty after restart", got.Model)
	}
	if got.State != store.AgentBusy {
		t.Errorf("state = %q, want busy", got.State)
	}
}

func TestAgyTurnStartRepairsWithoutKeepingTheOldEndpoint(t *testing.T) {
	a, _ := newForeignApp(t)
	stubProcessChain(t, "agy")
	const id = "1208f8ee"
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID:         id,
		Harness:    "agy",
		PID:        deadPID,
		Endpoint:   "localhost:64177/" + foreignConvID,
		Token:      "old-csrf",
		CWD:        "/old-agy",
		Name:       "old-agy",
		Model:      "old-model",
		LaunchedBy: "recado://local/manager",
		State:      store.AgentBusy,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "localhost:9999")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "inherited-csrf")
	input := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/agy-repo"}`, foreignConvID)
	if out := strings.TrimSpace(mustExec(t, a, input, "hook", "agy", "turn-start")); out != "{}" {
		t.Errorf("turn-start printed %q, want {}", out)
	}
	got := lookedUpAgent(t, a, id)
	if got.PID != os.Getppid() {
		t.Errorf("pid = %d, want %d", got.PID, os.Getppid())
	}
	if got.Endpoint != "" || got.Token != "" {
		t.Errorf("endpoint/token = %q/%q, want empty so nothing learnt from the old process stays", got.Endpoint, got.Token)
	}
	if got.CWD != "/tmp/agy-repo" || got.Name != store.DeriveName("/tmp/agy-repo") {
		t.Errorf("cwd/name = %q/%q, want /tmp/agy-repo/%q", got.CWD, got.Name, store.DeriveName("/tmp/agy-repo"))
	}
	if got.Model != "" {
		t.Errorf("model = %q, want empty after restart", got.Model)
	}
	if got.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by = %q, want the creator kept", got.LaunchedBy)
	}
	if got.State != store.AgentBusy {
		t.Errorf("state = %q, want busy", got.State)
	}
}

func TestClaudeTurnHookFindsItsProcessOnceWithoutRex(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", "")
	t.Setenv("RECADO_ADDR", "01a177db")
	dir := t.TempDir()
	calls := filepath.Join(dir, "ps.log")
	script := fmt.Sprintf("#!/bin/sh\necho call >> %q\necho %q\n", calls, fmt.Sprintf("%d 1 /usr/local/bin/claude", os.Getppid()))
	if err := writeExecutable(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID:       "01a177db",
		Harness:  "claude",
		PID:      os.Getppid(),
		Endpoint: "sock",
		State:    store.AgentIdle,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "block-1")
	rexCalls := 0
	a.rex = func(...string) ([]byte, error) {
		rexCalls++
		return []byte(`{"session_id":"session:abc"}`), nil
	}

	prompt := `{` + claudeSession + `,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`
	mustExec(t, a, prompt, "hook", "claude", "turn-start")
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != 1 {
		t.Errorf("process listings for one turn hook = %d, want 1", got)
	}
	if rexCalls != 0 {
		t.Errorf("rex calls for a known session's turn hook = %d, want 0", rexCalls)
	}
}

func TestClaudePromptStateHookReadsOnlyWhenNothingChanges(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_ADDR", "")
	dir := t.TempDir()
	calls := filepath.Join(dir, "ps.log")
	script := fmt.Sprintf("#!/bin/sh\necho call >> %q\necho %q\n", calls, fmt.Sprintf("%d 1 /usr/local/bin/claude", os.Getpid()))
	if err := writeExecutable(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID: "01a177db", Harness: "claude", PID: os.Getpid(), State: store.AgentBusy,
	}); err != nil {
		t.Fatal(err)
	}
	rexCalls := 0
	a.rex = func(...string) ([]byte, error) {
		rexCalls++
		return nil, nil
	}
	agents := filepath.Join(a.Root, "agents")
	if err := os.Chmod(agents, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(agents, 0o700) })

	input := `{` + claudeSession + `,"hook_event_name":"PostToolUse","tool_name":"Bash"}`
	if out := mustExec(t, a, input, "hook", "claude", "resumed"); out != "" {
		t.Errorf("resumed wrote %q, want nothing", out)
	}
	if got := claudeEntry(t, a, "01a177db"); got.State != store.AgentBusy {
		t.Errorf("state = %q, want busy", got.State)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Errorf("ps ran, want none: %v", err)
	}
	if rexCalls != 0 {
		t.Errorf("rex ran %d times, want none", rexCalls)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "mail", "01a177db")); !os.IsNotExist(err) {
		t.Errorf("no-op created a mailbox: %v", err)
	}
}
