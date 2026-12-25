package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
)

func TestClaudeLaunchedRecordsCreatorAndModel(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("RECADO_ADDR", "worker")
	t.Setenv("RECADO_MANAGER", "recado://local/manager")
	input := `{` + claudeSession + `,"hook_event_name":"SessionStart","model":"claude-sonnet-4-5"}`
	mustExec(t, a, input, "hook", "claude", "session-start")

	got := claudeEntry(t, a, "worker")
	if got.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by = %q, want the creating manager address", got.LaunchedBy)
	}
	if got.Model != "claude-sonnet-4-5" {
		t.Errorf("model = %q, want the model the session reported", got.Model)
	}
}

func TestClaudeNestedInAnotherSessionDoesNotRecordCreator(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("RECADO_HARNESS", "claude")
	t.Setenv("RECADO_ADDR", "recado://local/boss")
	t.Setenv("RECADO_MANAGER", "recado://local/manager")
	input := `{` + claudeSession + `,"hook_event_name":"SessionStart"}`
	mustExec(t, a, input, "hook", "claude", "session-start")

	got := claudeEntry(t, a, "01a177db")
	if got.LaunchedBy != "" {
		t.Errorf("nested launched_by = %q, want none: its parent inherited RECADO_MANAGER", got.LaunchedBy)
	}
}

func TestClaudeCompactionKeepsTheRecordedModel(t *testing.T) {
	a := newClaudeApp(t)
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("RECADO_ADDR", "worker")
	first := `{` + claudeSession + `,"hook_event_name":"SessionStart","model":"claude-sonnet-4-5"}`
	mustExec(t, a, first, "hook", "claude", "session-start")
	if got := claudeEntry(t, a, "worker").Model; got != "claude-sonnet-4-5" {
		t.Fatalf("model = %q, want the model the session reported", got)
	}

	compact := `{` + claudeSession + `,"hook_event_name":"SessionStart","source":"compact"}`
	mustExec(t, a, compact, "hook", "claude", "session-start", "--store")
	if got := claudeEntry(t, a, "worker").Model; got != "claude-sonnet-4-5" {
		t.Errorf("model after compaction = %q, want the model kept", got)
	}
}

func TestPiHookTrimsTheReportedModel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model string
		want  string
	}{
		{"whitespace only is no model", "   ", ""},
		{"surrounding spaces are trimmed", "  gpt-6-luna  ", "gpt-6-luna"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{
				Root:       filepath.Join(t.TempDir(), "state"),
				Harnesses:  harness.Set{&harness.Pi{Home: t.TempDir()}},
				Machines:   testMachines(t),
				startRelay: testRelayStarter,
			}
			t.Setenv("RECADO_ADDR", "worker")
			t.Setenv("RECADO_HARNESS", "pi")
			t.Setenv("RECADO_MANAGER", "")
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

			mustExec(t, a, "", "hook", "pi", "session-start", "--model", tc.model)
			if got := claudeEntry(t, a, "worker").Model; got != tc.want {
				t.Errorf("model = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPiHookRecordsModelAndLaunchedFlag(t *testing.T) {
	a := &app{
		Root:       filepath.Join(t.TempDir(), "state"),
		Harnesses:  harness.Set{&harness.Pi{Home: t.TempDir()}},
		Machines:   testMachines(t),
		startRelay: testRelayStarter,
	}
	t.Setenv("RECADO_ADDR", "worker")
	t.Setenv("RECADO_HARNESS", "pi")
	t.Setenv("RECADO_MANAGER", "recado://local/manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))

	mustExec(t, a, "", "hook", "pi", "session-start", "--model", "fake-model", "--launched")
	got := claudeEntry(t, a, "worker")
	if got.Model != "fake-model" {
		t.Errorf("model = %q, want the model the shim reported", got.Model)
	}
	if got.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by = %q, want the creating manager address", got.LaunchedBy)
	}

	mustExec(t, a, "", "hook", "pi", "session-start", "--launched")
	got = claudeEntry(t, a, "worker")
	if got.Model != "fake-model" {
		t.Errorf("model of a continued session with no reported model = %q, want it kept", got.Model)
	}
	if got.LaunchedBy != "recado://local/manager" {
		t.Errorf("launched_by of a continued session = %q, want the creator kept", got.LaunchedBy)
	}

	t.Setenv("RECADO_ADDR", "nested")
	mustExec(t, a, "", "hook", "pi", "session-start")
	if got := claudeEntry(t, a, "nested"); got.LaunchedBy != "" {
		t.Errorf("nested launched_by = %q, want none: its parent inherited RECADO_MANAGER", got.LaunchedBy)
	}
}
