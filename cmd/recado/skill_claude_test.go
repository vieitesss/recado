package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
)

// claudeOnPath puts only a claude of that release on PATH; "" leaves PATH with
// no claude at all.
func claudeOnPath(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	if version != "" {
		script := "#!/bin/sh\necho '" + version + " (Claude Code)'\n"
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
}

func claudeApp(t *testing.T) (*app, string) {
	t.Helper()
	claudeOnPath(t, "2.1.335")
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{&harness.Claude{Home: home}}}
	return a, filepath.Join(home, ".claude", "settings.json")
}

const userSettings = `{
  "model": "opus",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Grep",
        "hooks": [{"type": "command", "command": "~/.claude/hooks/gate"}]
      }
    ]
  }
}
`

func TestSkillInstallsClaudeHooks(t *testing.T) {
	a, settings := claudeApp(t)
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(userSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	if out := mustExec(t, a, "", "skill", "setup"); !strings.Contains(lineWith(out, settings), "installed") {
		t.Errorf("skill setup = %q, want Claude Code's hooks installed", out)
	}
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"model": "opus"`, "~/.claude/hooks/gate", "recado hook claude session-start --store", "recado hook claude turn-start", "recado hook claude turn-end --hold", `"matcher": "permission_prompt"`, "recado hook claude asking", "recado hook claude resumed"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("settings do not hold %q:\n%s", want, data)
		}
	}
	if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, settings), "current") {
		t.Errorf("skill status = %q, want Claude Code's hooks current", out)
	}

	if out := mustExec(t, a, "", "skill", "remove"); !strings.Contains(lineWith(out, settings), "removed") {
		t.Errorf("skill remove = %q, want Claude Code's hooks removed", out)
	}
	data, err = os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "recado hook claude") {
		t.Errorf("recado's hooks are still there:\n%s", data)
	}
	if !strings.Contains(string(data), "~/.claude/hooks/gate") || !strings.Contains(string(data), `"model": "opus"`) {
		t.Errorf("removing recado's hooks changed the user's settings:\n%s", data)
	}
}

func TestSkillRefusesToTouchASettingsFileItCannotRead(t *testing.T) {
	a, settings := claudeApp(t)
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	broken := `{"model": "opus",`
	if err := os.WriteFile(settings, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"skill", "setup"}, {"skill", "status"}, {"skill", "remove"}} {
		if _, err := exec(t, a, "", args...); err == nil {
			t.Errorf("recado %s succeeded on a settings file that is not JSON", strings.Join(args, " "))
		}
		if got, err := os.ReadFile(settings); err != nil || string(got) != broken {
			t.Errorf("recado %s changed the settings file to %q, %v", strings.Join(args, " "), got, err)
		}
	}
}

// userEndHooks are the user's own hooks on the events recado also uses.
const userEndHooks = `{
  "hooks": {
    "StopFailure": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/alert"}]}],
    "Interrupt": [{"matcher": "user", "hooks": [{"type": "command", "command": "~/.claude/hooks/log"}]}]
  }
}
`

func writeSettings(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// installedCommands lists the hook commands the settings file runs, by event.
func installedCommands(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := decode[struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}](t, string(data))
	commands := map[string][]string{}
	for event, groups := range settings.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				commands[event] = append(commands[event], hook.Command)
			}
		}
	}
	return commands
}

func TestSkillInstallsTheClaudeHooksItsReleaseKnows(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		interrupt     bool
	}{
		{"oldest supported", "2.1.224", false},
		{"last without Interrupt", "2.1.334", false},
		{"first with Interrupt", "2.1.335", true},
		{"later", "2.2.0", true},
		{"version unreadable", "unknown", false},
		{"claude not on PATH", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, settings := claudeApp(t)
			claudeOnPath(t, tc.version)
			writeSettings(t, settings, userEndHooks)

			mustExec(t, a, "", "skill", "setup")
			mustExec(t, a, "", "skill", "setup")

			want := map[string][]string{
				"SessionStart":       {"recado hook claude session-start --store"},
				"UserPromptSubmit":   {"recado hook claude turn-start"},
				"Stop":               {"recado hook claude turn-end --hold"},
				"StopFailure":        {"~/.claude/hooks/alert", "recado hook claude turn-end"},
				"Notification":       {"recado hook claude asking"},
				"PostToolUse":        {"recado hook claude resumed"},
				"PostToolUseFailure": {"recado hook claude resumed"},
				"Interrupt":          {"~/.claude/hooks/log"},
			}
			if tc.interrupt {
				want["Interrupt"] = append(want["Interrupt"], "recado hook claude turn-end")
			}
			if got := installedCommands(t, settings); !reflect.DeepEqual(got, want) {
				t.Errorf("hooks after two setups = %v, want %v", got, want)
			}
			if out := mustExec(t, a, "", "skill", "status"); !strings.Contains(lineWith(out, settings), "current") {
				t.Errorf("skill status = %q, want Claude Code's hooks current", out)
			}
		})
	}
}

// threeHooks is what earlier recado releases installed.
const threeHooks = `{
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "recado hook claude session-start --store"}]}],
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "recado hook claude turn-start"}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "recado hook claude turn-end --hold"}]}]
  }
}
`

func wantOutdatedClaudeHooks(t *testing.T, a *app, settings string) {
	t.Helper()
	out := mustExec(t, a, "", "skill", "status")
	if !strings.Contains(lineWith(out, settings), "outdated") {
		t.Errorf("skill status = %q, want Claude Code's hooks outdated", out)
	}
	if !strings.Contains(out, "recado's hooks are outdated; run recado skill setup") {
		t.Errorf("skill status = %q, want the check to say to run setup", out)
	}
}

func TestSkillStatusReportsOutdatedClaudeHooks(t *testing.T) {
	for _, version := range []string{"2.1.224", "2.1.355"} {
		t.Run("three hooks on "+version, func(t *testing.T) {
			a, settings := claudeApp(t)
			claudeOnPath(t, version)
			writeSettings(t, settings, threeHooks)
			wantOutdatedClaudeHooks(t, a, settings)
		})
	}

	t.Run("claude upgraded after setup", func(t *testing.T) {
		a, settings := claudeApp(t)
		claudeOnPath(t, "2.1.224")
		mustExec(t, a, "", "skill", "setup")
		claudeOnPath(t, "2.1.335")
		// The later command is its own process, with its own harnesses.
		a.Harnesses = harness.Set{&harness.Claude{Home: os.Getenv("HOME")}}
		wantOutdatedClaudeHooks(t, a, settings)
	})
}

// countedClaude puts on PATH a claude that records each run in the returned file.
func countedClaude(t *testing.T, version string) string {
	t.Helper()
	bin := t.TempDir()
	runs := filepath.Join(bin, "runs")
	script := "#!/bin/sh\necho run >>'" + runs + "'\necho '" + version + " (Claude Code)'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return runs
}

func claudeRuns(t *testing.T, runs string) int {
	t.Helper()
	data, err := os.ReadFile(runs)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "run\n")
}

func TestSkillRemoveDoesNotRunClaude(t *testing.T) {
	a, settings := claudeApp(t)
	writeSettings(t, settings, userEndHooks)
	mustExec(t, a, "", "skill", "setup")
	runs := countedClaude(t, "2.1.224")
	// Setup's harness has the release cached; remove is its own process.
	a.Harnesses = harness.Set{&harness.Claude{Home: os.Getenv("HOME")}}

	mustExec(t, a, "", "skill", "remove")

	want := map[string][]string{
		"StopFailure": {"~/.claude/hooks/alert"},
		"Interrupt":   {"~/.claude/hooks/log"},
	}
	if got := installedCommands(t, settings); !reflect.DeepEqual(got, want) {
		t.Errorf("commands after remove = %v, want %v", got, want)
	}
	if n := claudeRuns(t, runs); n != 0 {
		t.Errorf("claude ran %d times, want none", n)
	}
}

func TestSkillStatusReadsTheClaudeVersionOnce(t *testing.T) {
	a, _ := claudeApp(t)
	mustExec(t, a, "", "skill", "setup")
	runs := countedClaude(t, "2.1.335")
	// Each command is its own process, with its own harnesses.
	a.Harnesses = harness.Set{&harness.Claude{Home: os.Getenv("HOME")}}

	mustExec(t, a, "", "skill", "status")

	if n := claudeRuns(t, runs); n != 1 {
		t.Errorf("claude ran %d times, want once", n)
	}
}

func TestSkillDoesNotTrustAClaudeThatFails(t *testing.T) {
	a, settings := claudeApp(t)
	bin := t.TempDir()
	script := "#!/bin/sh\necho '2.1.355 (Claude Code)'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	writeSettings(t, settings, userEndHooks)

	mustExec(t, a, "", "skill", "setup")
	out := mustExec(t, a, "", "skill", "status")

	if got := installedCommands(t, settings)["Interrupt"]; !reflect.DeepEqual(got, []string{"~/.claude/hooks/log"}) {
		t.Errorf("Interrupt commands = %v, want only the user's", got)
	}
	if !strings.Contains(out, "claude --version: exit status 1") {
		t.Errorf("status = %q, want the failing claude reported", out)
	}
}
