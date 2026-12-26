package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

func codexPromptInput(thread, event string) string {
	return fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/repo","hook_event_name":%q,"tool_name":"Bash","permission_mode":"default"}`, thread, event)
}

func codexHookInputFor(thread, event string) string {
	return fmt.Sprintf(`{"session_id":%q,"cwd":"/tmp/repo","hook_event_name":%q}`, thread, event)
}

func runCodexPromptHook(t *testing.T, a *app, addr, event, payload string) {
	t.Helper()
	codexHookEnv(t, addr)
	out, err := exec(t, a, payload, "hook", "codex", event)
	if err != nil || out != "" {
		t.Fatalf("hook codex %s with %q = %q, %v; want exit 0 and no output", event, payload, out, err)
	}
}

func startCodexTurn(t *testing.T, a *app, addr, thread string) {
	t.Helper()
	codexHookEnv(t, addr)
	mustExec(t, a, codexHookInputFor(thread, "UserPromptSubmit"), "hook", "codex", "turn-start")
}

func TestCodexPermissionPromptAsksAndToolResumes(t *testing.T) {
	a, _ := newForeignApp(t)
	log := fastCodexStub(t)
	startCodexAt(t, a, "", codexThreadA)
	idle := lookedUpAgent(t, a, codexID)
	if idle.State != store.AgentIdle || idle.Endpoint != codexThreadA {
		t.Fatalf("started codex = state %q endpoint %q, want idle on thread A", idle.State, idle.Endpoint)
	}

	runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
	stillIdle := lookedUpAgent(t, a, codexID)
	if stillIdle.State != store.AgentIdle || stillIdle.StateTS != idle.StateTS {
		t.Errorf("asking on idle = %s at %s, want idle at %s", stillIdle.State, stillIdle.StateTS, idle.StateTS)
	}

	startCodexTurn(t, a, "", codexThreadA)
	busy := lookedUpAgent(t, a, codexID)
	if busy.State != store.AgentBusy {
		t.Fatalf("state after turn-start = %q, want busy", busy.State)
	}
	runCodexPromptHook(t, a, "", "resumed", codexPromptInput(codexThreadA, "PostToolUse"))
	stillBusy := lookedUpAgent(t, a, codexID)
	if stillBusy.State != store.AgentBusy || stillBusy.StateTS != busy.StateTS {
		t.Errorf("resumed on busy = %s at %s, want busy at %s", stillBusy.State, stillBusy.StateTS, busy.StateTS)
	}

	waiting := sendCodex(t, a, codexID, "waiting")
	wantStatus(t, a, waiting, "stored")
	if got := codexPushes(t, log); got != 0 {
		t.Errorf("pushes to busy Codex = %d, want 0", got)
	}

	runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
	asking := lookedUpAgent(t, a, codexID)
	if asking.State != store.AgentAsking {
		t.Fatalf("state after PermissionRequest = %q, want asking", asking.State)
	}
	wantStatus(t, a, waiting, "stored")
	second := sendCodex(t, a, codexID, "while asking")
	wantStatus(t, a, second, "stored")
	if got := codexPushes(t, log); got != 0 {
		t.Errorf("pushes while asking = %d, want 0: asking is busy for delivery", got)
	}
	runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
	stillAsking := lookedUpAgent(t, a, codexID)
	if stillAsking.State != store.AgentAsking || stillAsking.StateTS != asking.StateTS {
		t.Errorf("second asking = %s at %s, want asking at %s", stillAsking.State, stillAsking.StateTS, asking.StateTS)
	}

	runCodexPromptHook(t, a, "", "resumed", codexPromptInput(codexThreadA, "PostToolUse"))
	if got := lookedUpAgent(t, a, codexID); got.State != store.AgentBusy {
		t.Errorf("state after PostToolUse = %q, want busy", got.State)
	}
	wantStatus(t, a, waiting, "stored")
	wantStatus(t, a, second, "stored")
	if got := codexPushes(t, log); got != 0 {
		t.Errorf("pushes after resumed = %d, want 0 while busy", got)
	}
}

func TestCodexStopAndInterruptClearAsking(t *testing.T) {
	for _, tc := range []struct {
		name   string
		event  string
		args   []string
		input  string
		status store.AgentState
	}{
		{"stop", "turn-end", []string{"--hold"}, "Stop", store.AgentIdle},
		{"interrupt", "interrupt", nil, "Interrupt", store.AgentBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newForeignApp(t)
			fastCodexStub(t)
			startCodexAt(t, a, "", codexThreadA)
			startCodexTurn(t, a, "", codexThreadA)
			runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
			if got := lookedUpAgent(t, a, codexID).State; got != store.AgentAsking {
				t.Fatalf("state before %s = %q, want asking", tc.name, got)
			}

			codexHookEnv(t, "")
			args := append([]string{"hook", "codex", tc.event}, tc.args...)
			if out, err := exec(t, a, codexHookInputFor(codexThreadA, tc.input), args...); err != nil || out != "" {
				t.Fatalf("%s = %q, %v; want exit 0 and no output", tc.name, out, err)
			}
			if got := lookedUpAgent(t, a, codexID).State; got != tc.status {
				t.Errorf("state after %s = %q, want %q", tc.name, got, tc.status)
			}
		})
	}
}

func TestCodexPromptHooksActOnlyOnTheirOwnThread(t *testing.T) {
	a, _ := newForeignApp(t)
	fastCodexStub(t)
	startCodexAt(t, a, "worker", codexThreadA)
	startCodexTurn(t, a, "worker", codexThreadA)
	runCodexPromptHook(t, a, "worker", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
	if got := lookedUpAgent(t, a, "worker").State; got != store.AgentAsking {
		t.Fatalf("state on thread A = %q, want asking", got)
	}

	// /new replaces the thread on the same launched session address.
	startCodexAt(t, a, "worker", codexThreadB)
	startCodexTurn(t, a, "worker", codexThreadB)
	runCodexPromptHook(t, a, "worker", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
	agent := lookedUpAgent(t, a, "worker")
	if agent.Endpoint != codexThreadB || agent.State != store.AgentBusy {
		t.Errorf("late asking of thread A = endpoint %q state %q, want thread B busy", agent.Endpoint, agent.State)
	}

	runCodexPromptHook(t, a, "worker", "asking", codexPromptInput(codexThreadB, "PermissionRequest"))
	if got := lookedUpAgent(t, a, "worker").State; got != store.AgentAsking {
		t.Fatalf("state on thread B = %q, want asking", got)
	}
	runCodexPromptHook(t, a, "worker", "resumed", codexPromptInput(codexThreadA, "PostToolUse"))
	if got := lookedUpAgent(t, a, "worker").State; got != store.AgentAsking {
		t.Errorf("late resumed of thread A cleared thread B's asking: state = %q, want asking", got)
	}
	runCodexPromptHook(t, a, "worker", "resumed", codexPromptInput(codexThreadB, "PostToolUse"))
	if got := lookedUpAgent(t, a, "worker").State; got != store.AgentBusy {
		t.Errorf("state after thread B's PostToolUse = %q, want busy", got)
	}
}

func TestCodexPromptHooksDoNotBringAGoneSessionBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event string
		from  store.AgentState
		input string
	}{
		{"asking after SessionEnd", "asking", store.AgentBusy, "PermissionRequest"},
		{"resumed after SessionEnd", "resumed", store.AgentAsking, "PostToolUse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newForeignApp(t)
			fastCodexStub(t)
			startCodexAt(t, a, "", codexThreadA)
			startCodexTurn(t, a, "", codexThreadA)
			if tc.from == store.AgentAsking {
				runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
			}
			if out := endCodexAt(t, a, "", codexThreadA); out != "" {
				t.Fatalf("session-end output = %q, want nothing", out)
			}
			startCodexAt(t, a, "", codexThreadB)
			archived := filepath.Join(a.Root, "agents", "gone", codexID+".json")
			if _, err := os.Stat(archived); err != nil {
				t.Fatalf("gone session was not archived: %v", err)
			}

			runCodexPromptHook(t, a, "", tc.event, codexPromptInput(codexThreadA, tc.input))
			got := lookedUpAgent(t, a, codexID)
			if got.State != tc.from || !got.Retired || got.Live() {
				t.Errorf("%s changed the gone session: state %q retired %v live %v; want %q retired and gone", tc.event, got.State, got.Retired, got.Live(), tc.from)
			}
			if _, err := os.Stat(archived); err != nil {
				t.Errorf("gone session left the archive: %v", err)
			}
			active := filepath.Join(a.Root, "agents", codexID+".json")
			if _, err := os.Stat(active); !os.IsNotExist(err) {
				t.Errorf("gone session came back to the active directory: %v", err)
			}
		})
	}
}

func TestCodexPromptStateHooksStaySilentWhenAnythingFails(t *testing.T) {
	t.Run("bad input and no session id", func(t *testing.T) {
		a, _ := newForeignApp(t)
		for _, event := range []string{"asking", "resumed"} {
			for _, input := range []string{"", "{}", "{not json", `{"session_id":42}`, `{"session_id":"!!!"}`} {
				runCodexPromptHook(t, a, "", event, input)
			}
		}
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Lookup(codexID); err == nil {
			t.Errorf("ignored prompt hooks registered %s", codexID)
		}
	})

	t.Run("no entry", func(t *testing.T) {
		a, _ := newForeignApp(t)
		for _, event := range []string{"asking", "resumed"} {
			runCodexPromptHook(t, a, "", event, codexPromptInput(codexThreadA, "PostToolUse"))
		}
		st, err := a.store()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Lookup(codexID); err == nil {
			t.Errorf("prompt hook with no entry registered %s", codexID)
		}
		if _, err := os.Stat(filepath.Join(a.Root, "mail", codexID)); !os.IsNotExist(err) {
			t.Errorf("prompt hook with no entry created a mailbox: %v", err)
		}
	})

	t.Run("damaged entry", func(t *testing.T) {
		a, _ := newForeignApp(t)
		startCodexAt(t, a, "", codexThreadA)
		path := filepath.Join(a.Root, "agents", codexID+".json")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, event := range []string{"asking", "resumed"} {
			runCodexPromptHook(t, a, "", event, codexPromptInput(codexThreadA, "PostToolUse"))
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "{not json" {
			t.Errorf("damaged entry after prompt hooks = %q, %v; want untouched", data, err)
		}
	})

	t.Run("read-only state directory", func(t *testing.T) {
		a, _ := newForeignApp(t)
		fastCodexStub(t)
		startCodexAt(t, a, "", codexThreadA)
		startCodexTurn(t, a, "", codexThreadA)
		readOnly := func(on bool) {
			t.Helper()
			dirMode, fileMode := os.FileMode(0o700), os.FileMode(0o600)
			if on {
				dirMode, fileMode = 0o500, 0o400
			}
			if err := setTreeModes(a.Root, dirMode, fileMode); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _ = setTreeModes(a.Root, 0o700, 0o600) })

		readOnly(true)
		runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
		readOnly(false)
		if got := lookedUpAgent(t, a, codexID).State; got != store.AgentBusy {
			t.Errorf("state after failed asking = %q, want busy", got)
		}

		runCodexPromptHook(t, a, "", "asking", codexPromptInput(codexThreadA, "PermissionRequest"))
		if got := lookedUpAgent(t, a, codexID).State; got != store.AgentAsking {
			t.Fatalf("state before resumed = %q, want asking", got)
		}
		readOnly(true)
		runCodexPromptHook(t, a, "", "resumed", codexPromptInput(codexThreadA, "PostToolUse"))
		readOnly(false)
		if got := lookedUpAgent(t, a, codexID).State; got != store.AgentAsking {
			t.Errorf("state after failed resumed = %q, want asking", got)
		}

		readOnly(true)
		codexHookEnv(t, "")
		if _, err := exec(t, a, codexHookInputFor(codexThreadA, "Stop"), "hook", "codex", "turn-end", "--hold"); err == nil {
			t.Errorf("turn-end on a read-only state dir succeeded, want its error reported")
		}
	})
}

func TestCodexPromptStateHookReadsOnlyWhenNothingChanges(t *testing.T) {
	a, _ := newForeignApp(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "ps.log")
	script := fmt.Sprintf("#!/bin/sh\necho call >> %q\necho %q\n", calls, fmt.Sprintf("%d 1 /usr/local/bin/codex", os.Getpid()))
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{
		ID: codexID, Harness: "codex", PID: os.Getpid(), Endpoint: codexThreadA,
		State: store.AgentBusy, Started: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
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

	runCodexPromptHook(t, a, "", "resumed", codexPromptInput(codexThreadA, "PostToolUse"))
	if got := lookedUpAgent(t, a, codexID); got.State != store.AgentBusy {
		t.Errorf("state = %q, want busy", got.State)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Errorf("ps ran, want none: %v", err)
	}
	if rexCalls != 0 {
		t.Errorf("rex ran %d times, want none", rexCalls)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "mail", codexID)); !os.IsNotExist(err) {
		t.Errorf("no-op created a mailbox: %v", err)
	}
}
