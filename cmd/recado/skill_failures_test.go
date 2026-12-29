package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/skill"
)

// failingBed is every harness under one home. In each step of the skill
// commands, the first file is one a test can make fail, so the rest show that
// the step and the command went on.
type failingBed struct {
	a *app

	skill, shim, hooks string    // the files a test breaks
	otherFiles         []string  // the other skills and shims
	otherHooks         [2]string // the other settings files
}

func newFailingBed(t *testing.T) failingBed {
	t.Helper()
	claudeOnPath(t, "2.1.335")
	home := t.TempDir()
	t.Setenv("HOME", home)
	codex := filepath.Join(home, ".codex")
	targets := skill.Targets(home)
	return failingBed{
		a: &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{
			&harness.Claude{Home: home},
			&harness.Pi{Home: home},
			&harness.OpenCode{Home: home},
			&harness.Codex{Home: codex},
			&harness.Agy{Home: home},
		}},
		skill: filepath.Join(targets[0].Dir, "SKILL.md"),
		shim:  filepath.Join(home, ".pi", "agent", "extensions", "recado.ts"),
		hooks: filepath.Join(home, ".claude", "settings.json"),
		otherFiles: []string{
			filepath.Join(targets[1].Dir, "SKILL.md"),
			filepath.Join(targets[2].Dir, "SKILL.md"),
			filepath.Join(home, ".config", "opencode", "plugins", "recado.js"),
		},
		otherHooks: [2]string{
			filepath.Join(codex, "hooks.json"),
			filepath.Join(home, ".gemini", "config", "hooks.json"),
		},
	}
}

// execFailing runs a skill command that must exit 1 and name every one of
// failed in its error.
func execFailing(t *testing.T, a *app, command string, failed ...string) string {
	t.Helper()
	out, err := exec(t, a, "", "skill", command)
	if err == nil {
		t.Fatalf("skill %s succeeded:\n%s", command, out)
	}
	if code := exitCode(err); code != 1 {
		t.Errorf("skill %s exits %d, want 1", command, code)
	}
	for _, path := range failed {
		if !strings.Contains(err.Error(), path) {
			t.Errorf("skill %s does not report %s: %v", command, path, err)
		}
	}
	return out
}

const (
	unowned    = "not recado's\n"
	unreadable = "{"
)

// breakAll puts a file of the user's where recado wants its skill and its shim,
// and leaves a settings file it cannot parse.
func (b failingBed) breakAll(t *testing.T) {
	t.Helper()
	writeSettings(t, b.skill, unowned)
	writeSettings(t, b.shim, unowned)
	writeSettings(t, b.hooks, unreadable)
}

func (b failingBed) wantUntouched(t *testing.T) {
	t.Helper()
	for path, want := range map[string]string{b.skill: unowned, b.shim: unowned, b.hooks: unreadable} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want it untouched", path, got, err)
		}
	}
}

// others is every file the commands handle besides the ones a test breaks.
func (b failingBed) others() []string {
	return append(append([]string{}, b.otherFiles...), b.otherHooks[:]...)
}

func TestSkillSetupDoesEveryPartItCan(t *testing.T) {
	b := newFailingBed(t)
	b.breakAll(t)

	out := execFailing(t, b.a, "setup", b.skill, b.shim, b.hooks)

	for _, path := range b.others() {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("skill setup did not install %s: %v", path, err)
		}
	}
	for _, path := range b.otherHooks {
		if !strings.Contains(lineWith(out, path), "installed") {
			t.Errorf("skill setup = %q, want %s installed", out, path)
		}
	}
	b.wantUntouched(t)
}

func TestSkillRemoveDoesEveryPartItCan(t *testing.T) {
	b := newFailingBed(t)
	mustExec(t, b.a, "", "skill", "setup")
	b.breakAll(t)

	out := execFailing(t, b.a, "remove", b.skill, b.shim, b.hooks)

	for _, path := range b.others() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("skill remove left %s: %v", path, err)
		}
		if !strings.Contains(out, "removed    "+filepath.Dir(path)) && !strings.Contains(out, "removed    "+path) {
			t.Errorf("skill remove = %q, want %s removed", out, path)
		}
	}
	b.wantUntouched(t)
}

// A file that is not recado's is a state for status to report, so what fails
// here is one it cannot read.
func TestSkillStatusReportsEveryPartItCan(t *testing.T) {
	b := newFailingBed(t)
	mustExec(t, b.a, "", "skill", "setup")
	for _, path := range []string{b.skill, b.shim} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeSettings(t, b.hooks, unreadable)

	out := execFailing(t, b.a, "status", b.skill, b.shim, b.hooks)

	for _, path := range b.others() {
		line := lineWith(out, path)
		if line == "" { // a skill is reported by its directory
			line = lineWith(out, filepath.Dir(path))
		}
		if !strings.Contains(line, "current") {
			t.Errorf("skill status = %q, want %s current", out, path)
		}
	}
}

func TestSkillReportsUnresolvedShimDirectories(t *testing.T) {
	home := t.TempDir()
	// With no HOME, a relative path lands here.
	cwd := t.TempDir()
	t.Chdir(cwd)
	// None of the owner's harnesses: status would run them without a home.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{
		&harness.Pi{},
		&harness.OpenCode{},
		&harness.Agy{Home: home},
	}}
	for _, command := range []string{"setup", "status"} {
		t.Run(command, func(t *testing.T) {
			out, err := exec(t, a, "", "skill", command)
			if code := exitCode(err); code != 1 {
				t.Fatalf("skill %s exits %d, want 1: %v", command, code, err)
			}
			for _, want := range []string{"Pi extension", "Opencode extension", "$HOME"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("skill %s error = %v, want it to mention %q", command, err, want)
				}
			}
			if command == "setup" {
				hooks := filepath.Join(home, ".gemini", "config", "hooks.json")
				if !strings.Contains(lineWith(out, hooks), "installed") {
					t.Errorf("skill setup = %q, want %s installed", out, hooks)
				}
			}
		})
	}
	if written, err := os.ReadDir(cwd); err != nil || len(written) > 0 {
		t.Errorf("the working directory got %v (%v), want nothing", written, err)
	}
}

// Without a home directory there are no skill directories and no place for
// Codex's hooks, but the harnesses that know their home are still served.
func TestSkillSetupGoesOnWithoutAHomeDirectory(t *testing.T) {
	claudeOnPath(t, "2.1.335")
	home := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("CODEX_HOME", "")
	a := &app{Root: filepath.Join(t.TempDir(), "state"), Harnesses: harness.Set{
		&harness.Codex{},
		&harness.Agy{Home: home},
	}}

	out, err := exec(t, a, "", "skill", "setup")

	if code := exitCode(err); code != 1 {
		t.Errorf("skill setup exits %d, want 1: %v", code, err)
	}
	hooks := filepath.Join(home, ".gemini", "config", "hooks.json")
	if !strings.Contains(lineWith(out, hooks), "installed") {
		t.Errorf("skill setup = %q, want %s installed", out, hooks)
	}
}

func TestPlainSkillPrintsTheGuide(t *testing.T) {
	a, _ := newTestApp(t, true)
	if out := mustExec(t, a, "", "skill"); out != skill.Guide {
		t.Errorf("skill printed %d bytes, want the guide's %d", len(out), len(skill.Guide))
	}
}

func TestSkillSubagentsPrintsTheGuide(t *testing.T) {
	a, _ := newTestApp(t, true)
	if out := mustExec(t, a, "", "skill", "subagents"); out != skill.SubagentsGuide {
		t.Errorf("skill subagents printed %d bytes, want the guide's %d", len(out), len(skill.SubagentsGuide))
	}
}

func TestSkillUsageErrorsExit2(t *testing.T) {
	a, _ := claudeApp(t)
	for _, command := range []string{"setup", "status", "remove", "subagents"} {
		if _, err := exec(t, a, "", "skill", command, "extra"); exitCode(err) != 2 {
			t.Errorf("skill %s extra: %v, exits %d, want 2", command, err, exitCode(err))
		}
	}
}
