package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func newOpenCodeApp(t *testing.T) *app {
	t.Helper()
	for _, name := range []string{"RECADO_HARNESS", "RECADO_MANAGER", "RECADO_PID", "RECADO_ADDR"} {
		t.Setenv(name, "")
	}
	return &app{
		Root:       filepath.Join(t.TempDir(), "state"),
		Harnesses:  harness.Set{&harness.OpenCode{Home: t.TempDir()}},
		Machines:   testMachines(t),
		startRelay: testRelayStarter,
	}
}

func TestOpenCodeHooksRecordAndKeepModel(t *testing.T) {
	a := newOpenCodeApp(t)
	t.Setenv("RECADO_ADDR", "worker")
	t.Setenv("RECADO_HARNESS", "opencode")

	mustExec(t, a, "", "hook", "opencode", "session-start", "--model", "model-a")
	if got := claudeEntry(t, a, "worker").Model; got != "model-a" {
		t.Fatalf("model after start = %q, want the reported model", got)
	}
	mustExec(t, a, "", "hook", "opencode", "turn-start", "--model", "model-b")
	if got := claudeEntry(t, a, "worker").Model; got != "model-b" {
		t.Errorf("model after switch = %q, want the latest model", got)
	}
	mustExec(t, a, "", "hook", "opencode", "turn-end")
	if got := claudeEntry(t, a, "worker").Model; got != "model-b" {
		t.Errorf("model after a hook without a model = %q, want it kept", got)
	}
}

func TestLateHookFromReplacedProcessKeepsNewModel(t *testing.T) {
	a, _ := newTestApp(t, false)
	newPID, oldPID := startProcess(t), startProcess(t)
	as := func(pid int) {
		t.Setenv("RECADO_ADDR", "worker")
		t.Setenv("RECADO_PID", fmt.Sprintf("%d", pid))
	}

	as(newPID)
	mustExec(t, a, "", "hook", "fake", "session-start", "--model", "model-b")
	if got := claudeEntry(t, a, "worker").Model; got != "model-b" {
		t.Fatalf("model after start = %q, want the new process's model", got)
	}

	as(oldPID)
	mustExec(t, a, "", "hook", "fake", "turn-end", "--model", "model-stale")
	if got := claudeEntry(t, a, "worker").Model; got != "model-b" {
		t.Errorf("model after a late hook from the replaced process = %q, want model-b kept", got)
	}
}

func TestRecordHookModelKeepsAnEntryOfAnotherHarness(t *testing.T) {
	a := newOpenCodeApp(t)
	pid := startProcess(t)
	st, err := a.store()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Register(store.Agent{ID: "worker", Harness: "pi", PID: pid, Model: "own-model", State: store.AgentIdle}); err != nil {
		t.Fatal(err)
	}
	svc, err := a.service()
	if err != nil {
		t.Fatal(err)
	}
	if err := recordHookModel(svc, &harness.OpenCode{Home: t.TempDir()}, "worker", "other-model", pid); err != nil {
		t.Fatalf("recordHookModel = %v, want no error", err)
	}
	if got := claudeEntry(t, a, "worker").Model; got != "own-model" {
		t.Errorf("model = %q, want own-model kept: another harness owns the entry", got)
	}
}

func TestAgyHooksRecordModelName(t *testing.T) {
	a, _, _ := newAgyApp(t)
	const conv = "1208f8ee-309e-4f0b-bf0c-6a0aa1262060"
	start := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/repo","hookEventName":"SessionStart","modelName":"auto"}`, conv)
	mustExec(t, a, start, "hook", "agy", "session-start", "--store")
	if got := claudeEntry(t, a, "1208f8ee").Model; got != "auto" {
		t.Fatalf("model after start = %q, want auto", got)
	}
	turn := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/repo","hookEventName":"PreInvocation","modelName":"gemini-3-pro"}`, conv)
	mustExec(t, a, turn, "hook", "agy", "turn-start")
	if got := claudeEntry(t, a, "1208f8ee").Model; got != "gemini-3-pro" {
		t.Errorf("model after switch = %q, want the next hook's modelName", got)
	}
	modeless := fmt.Sprintf(`{"conversationId":%q,"cwd":"/tmp/repo","hookEventName":"PreInvocation"}`, conv)
	mustExec(t, a, modeless, "hook", "agy", "turn-start")
	if got := claudeEntry(t, a, "1208f8ee").Model; got != "gemini-3-pro" {
		t.Errorf("model after a hook without modelName = %q, want it kept", got)
	}
}
