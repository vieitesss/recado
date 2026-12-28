package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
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
