package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

const (
	codexThreadA = "01a22336-0000-7000-8000-969a76713fa4"
	codexThreadB = "01a22336-1111-7111-8111-969a1234abcd"
	codexID      = "76713fa4"
)

func writeCodexStub(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func fastCodexStub(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "codex.log")
	writeCodexStub(t, fmt.Sprintf("#!/bin/sh\nprintf 'push\\n' >> %q\n", log))
	return log
}

func codexPushes(t *testing.T, log string) int {
	t.Helper()
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func codexHookEnv(t *testing.T, addr string) {
	t.Helper()
	t.Setenv("RECADO_HARNESS", "")
	t.Setenv("RECADO_ADDR", addr)
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
}

func codexInput(thread string) string {
	return fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/repo","hook_event_name":"SessionStart","model":"gpt-6","source":"startup"}`, thread)
}

func codexEndInput(thread string) string {
	return fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/repo","hook_event_name":"SessionEnd","reason":"other"}`, thread)
}

func startCodexAt(t *testing.T, a *app, addr, thread string) {
	t.Helper()
	codexHookEnv(t, addr)
	mustExec(t, a, codexInput(thread), "hook", "codex", "session-start", "--store")
}

func endCodexAt(t *testing.T, a *app, addr, thread string) string {
	t.Helper()
	codexHookEnv(t, addr)
	out, err := exec(t, a, codexEndInput(thread), "hook", "codex", "session-end")
	if err != nil {
		t.Fatalf("recado hook codex session-end = %v", err)
	}
	return out
}

func sendCodex(t *testing.T, a *app, id, body string) string {
	t.Helper()
	codexHookEnv(t, "asker")
	return decode[sent](t, mustExec(t, a, "", "send", id, body, "--json")).Short
}

func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestCodexSessionEndReturnsQueuedMessagesForNextTurn(t *testing.T) {
	a, _ := newForeignApp(t)
	log := fastCodexStub(t)
	startCodexAt(t, a, "", codexThreadA)

	first := sendCodex(t, a, codexID, "first")
	if got := codexPushes(t, log); got != 1 {
		data, _ := os.ReadFile(log)
		t.Fatalf("pushes after queuing first = %d, want 1; log:\n%s", got, data)
	}
	wantStatus(t, a, first, "queued")

	if out := endCodexAt(t, a, "", codexThreadA); out != "" {
		t.Errorf("session-end output = %q, want nothing", out)
	}
	agent := lookedUpAgent(t, a, codexID)
	if !agent.Retired || agent.Live() {
		t.Errorf("agent after session-end = %+v, want retired and gone", agent)
	}
	wantStatus(t, a, first, "stored")

	second := sendCodex(t, a, codexID, "second")
	if got := codexPushes(t, log); got != 1 {
		t.Errorf("pushes after sending to the gone session = %d, want 1: nothing may be pushed to it", got)
	}
	wantStatus(t, a, first, "stored")
	wantStatus(t, a, second, "stored")

	codexHookEnv(t, "")
	decision := decode[stopDecision](t, mustExec(t, a, codexInput(codexThreadA), "hook", "codex", "turn-end", "--hold"))
	if decision.Decision != "block" || !strings.Contains(decision.Reason, "first") || !strings.Contains(decision.Reason, "second") {
		t.Errorf("turn-end decision = %+v, want both waiting messages handed over", decision)
	}
	wantStatus(t, a, first, "read")
	wantStatus(t, a, second, "read")
	agent = lookedUpAgent(t, a, codexID)
	if agent.Retired || !agent.Live() {
		t.Errorf("agent after its turn hook = %+v, want the same thread live again", agent)
	}
}

func TestCodexSessionEndTurnStartAlsoBringsTheThreadBack(t *testing.T) {
	a, _ := newForeignApp(t)
	fastCodexStub(t)
	startCodexAt(t, a, "", codexThreadA)
	endCodexAt(t, a, "", codexThreadA)

	codexHookEnv(t, "")
	mustExec(t, a, codexInput(codexThreadA), "hook", "codex", "turn-start")
	agent := lookedUpAgent(t, a, codexID)
	if agent.Retired || !agent.Live() {
		t.Errorf("agent after turn-start = %+v, want the same thread live again", agent)
	}
	if agent.State != "busy" {
		t.Errorf("agent state after turn-start = %q, want busy", agent.State)
	}
}

func TestCodexSessionEndNextSessionStartBringsTheThreadBack(t *testing.T) {
	a, _ := newForeignApp(t)
	fastCodexStub(t)
	startCodexAt(t, a, "", codexThreadA)
	endCodexAt(t, a, "", codexThreadA)

	startCodexAt(t, a, "", codexThreadA)
	agent := lookedUpAgent(t, a, codexID)
	if agent.Retired || !agent.Live() {
		t.Errorf("agent after its next session-start = %+v, want live again", agent)
	}
}

func TestCodexSessionEndIgnoresEventsThatAreNotThisSession(t *testing.T) {
	t.Run("no entry", func(t *testing.T) {
		a, _ := newForeignApp(t)
		fastCodexStub(t)
		if out := endCodexAt(t, a, "", codexThreadA); out != "" {
			t.Errorf("session-end output = %q, want nothing", out)
		}
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Lookup(codexID); err == nil {
			t.Errorf("session-end registered an agent that had no entry")
		}
	})

	t.Run("another recorded thread id", func(t *testing.T) {
		a, _ := newForeignApp(t)
		fastCodexStub(t)
		startCodexAt(t, a, "worker", codexThreadA)
		startCodexAt(t, a, "worker", codexThreadB)
		waiting := queueMessage(t, a, "worker", "waiting")

		if out := endCodexAt(t, a, "worker", codexThreadA); out != "" {
			t.Errorf("late session-end of the old thread printed %q, want nothing", out)
		}
		agent := lookedUpAgent(t, a, "worker")
		if agent.Retired || !agent.Live() {
			t.Errorf("agent after old thread's late session-end = %+v, want the new thread still live", agent)
		}
		if agent.Endpoint != codexThreadB {
			t.Errorf("agent endpoint = %q, want the new thread %q", agent.Endpoint, codexThreadB)
		}
		if state := messageState(t, a, "worker", waiting); state != store.StateQueued {
			t.Errorf("message state after old thread's late session-end = %q, want queued", state)
		}

		endCodexAt(t, a, "worker", codexThreadB)
		agent = lookedUpAgent(t, a, "worker")
		if !agent.Retired || agent.Live() {
			t.Errorf("agent after the recorded thread's session-end = %+v, want gone", agent)
		}
		if state := messageState(t, a, "worker", waiting); state != store.StateStored {
			t.Errorf("message state after the recorded thread's session-end = %q, want stored", state)
		}
	})

	t.Run("another process", func(t *testing.T) {
		a, _ := newForeignApp(t)
		fastCodexStub(t)
		startCodexAt(t, a, "", codexThreadA)
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		agent := lookedUpAgent(t, a, codexID)
		agent.PID = os.Getpid()
		if err := st.Register(agent); err != nil {
			t.Fatal(err)
		}
		waiting := queueMessage(t, a, codexID, "waiting")

		if out := endCodexAt(t, a, "", codexThreadA); out != "" {
			t.Errorf("another process's session-end output = %q, want nothing", out)
		}
		agent = lookedUpAgent(t, a, codexID)
		if agent.Retired || !agent.Live() || agent.PID != os.Getpid() {
			t.Errorf("agent after another process's session-end = %+v, want the live entry untouched", agent)
		}
		if state := messageState(t, a, codexID, waiting); state != store.StateQueued {
			t.Errorf("message state after another process's session-end = %q, want queued", state)
		}
	})

	t.Run("another harness", func(t *testing.T) {
		a, _ := newForeignApp(t)
		fastCodexStub(t)
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Register(store.Agent{
			ID:       codexID,
			Harness:  "claude",
			Endpoint: codexThreadA,
			PID:      os.Getppid(),
			State:    store.AgentIdle,
		}); err != nil {
			t.Fatal(err)
		}
		waiting := queueMessage(t, a, codexID, "waiting")

		if out := endCodexAt(t, a, "", codexThreadA); out != "" {
			t.Errorf("codex session-end over a claude entry printed %q, want nothing", out)
		}
		agent := lookedUpAgent(t, a, codexID)
		if agent.Harness != "claude" || agent.Retired || !agent.Live() {
			t.Errorf("agent after codex session-end = %+v, want the claude entry untouched", agent)
		}
		if state := messageState(t, a, codexID, waiting); state != store.StateQueued {
			t.Errorf("message state after codex session-end over claude = %q, want queued", state)
		}
	})
}

func TestCodexSessionEndDuringPushReturnsTheMessageToStored(t *testing.T) {
	a, _ := newForeignApp(t)
	log := filepath.Join(t.TempDir(), "codex.log")
	fifo := filepath.Join(t.TempDir(), "codex.fifo")
	started := filepath.Join(t.TempDir(), "started")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	writeCodexStub(t, fmt.Sprintf("#!/bin/sh\nprintf 'started\\n' >> %q\nread line < %q || true\nprintf 'push\\n' >> %q\n", started, fifo, log))
	startCodexAt(t, a, "", codexThreadA)

	type result struct {
		out string
		err error
	}
	codexHookEnv(t, "asker")
	sendCh := make(chan result, 1)
	go func() {
		out, err := exec(t, a, "", "send", codexID, "waiting", "--json")
		sendCh <- result{out, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if data, _ := os.ReadFile(started); len(data) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the codex stub never started its push")
		}
		time.Sleep(5 * time.Millisecond)
	}

	codexHookEnv(t, "")
	ended := make(chan result, 1)
	go func() {
		out, err := exec(t, a, codexEndInput(codexThreadA), "hook", "codex", "session-end")
		ended <- result{out, err}
	}()

	writer, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = writer.Write([]byte("\n"))
	_ = writer.Close()

	sendResult := waitFor(t, sendCh, "the in-flight send")
	if sendResult.err != nil {
		t.Fatalf("send during push = %v", sendResult.err)
	}
	short := decode[sent](t, sendResult.out).Short
	endResult := waitFor(t, ended, "session-end after the in-flight push")
	if endResult.err != nil {
		t.Fatalf("session-end = %v", endResult.err)
	}
	if endResult.out != "" {
		t.Errorf("session-end output = %q, want nothing", endResult.out)
	}
	wantStatus(t, a, short, "stored")
	agent := lookedUpAgent(t, a, codexID)
	if !agent.Retired || agent.Live() {
		t.Errorf("agent after session-end during push = %+v, want gone", agent)
	}
	if got := codexPushes(t, log); got != 1 {
		t.Errorf("pushes after the in-flight push = %d, want 1", got)
	}

	second := sendCodex(t, a, codexID, "later")
	wantStatus(t, a, second, "stored")
	if got := codexPushes(t, log); got != 1 {
		t.Errorf("pushes after ending = %d, want still 1: a gone session gets no push", got)
	}
}
