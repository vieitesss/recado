package launch_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchHelpDocumentsSession(t *testing.T) {
	f := newFixture(t)
	stdout, stderr, code := f.run("launch", "--help")
	if code != 0 {
		t.Fatalf("launch --help exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "--session NAME")
	assertContains(t, stdout, "works outside a Rex terminal")
	assertContains(t, stdout, "REX_BLOCK identifies the caller's Rex terminal")
	assertContains(t, stdout, "--session does not need REX_BLOCK or rex whoami")
	if f.readLog("rex.log") != "" {
		t.Fatalf("rex should not be called for --help")
	}
}

func TestLaunchWithSessionLocal(t *testing.T) {
	t.Run("creates new session in main checkout without REX_BLOCK", func(t *testing.T) {
		f := newFixture(t)
		f.unsetEnv("REX_BLOCK")
		wtDir := filepath.Join(f.root, "wt")
		createWorktree(t, f.repoDir, wtDir, "wt-session")

		stdout, stderr, code := f.runWithStdin("Work in a worktree.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget",
			"--cwd", wtDir, "--session", "fresh")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		rexLog := f.readLog("rex.log")
		assertNotContains(t, rexLog, "whoami")
		assertContains(t, rexLog, "local ls --json")
		assertContains(t, rexLog, "local new fresh -c "+f.repoDir+" --json")
		assertNotContains(t, rexLog, "local new fresh -c "+wtDir)
		assertContains(t, rexLog, "window new -s session:remote-fresh "+resp.Name)
	})

	t.Run("reuses existing named session and ignores the caller session", func(t *testing.T) {
		f := newFixture(t)
		f.writeFixtureFile("rex-sessions-local.json",
			`{"sessions":[{"label":"ops","session_id":"session:ops"}]}`)

		stdout, stderr, code := f.runWithStdin("Work in ops.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget",
			"--session", "ops")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		rexLog := f.readLog("rex.log")
		assertNotContains(t, rexLog, "whoami")
		assertNotContains(t, rexLog, "local new ops")
		assertContains(t, rexLog, "window new -s session:ops "+resp.Name)
		assertNotContains(t, rexLog, "window new -s session:test")
	})
}

func TestLaunchWithSessionRemote(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.unsetEnv("REX_BLOCK")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the remote widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--session", "ops")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)
	rexLog := rf.readLog("rex.log")
	assertContains(t, rexLog, "rpi ls --json")
	assertContains(t, rexLog, "rpi new ops -c "+rf.remoteHome+" --json")
	assertNotContains(t, rexLog, "rpi new subagents")
	assertContains(t, rexLog, "rpi window new -s session:remote-ops "+resp.Name+" -c "+rf.remoteWorktree(resp.Name))

	stdout, stderr, code = rf.runInDir(rf.workRepo, "Build another remote widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget2", "--session", "ops")
	if code != 0 {
		t.Fatalf("second launch exit = %d, stderr:\n%s", code, stderr)
	}
	resp2 := parseLaunchJSON(t, stdout)
	rexLog = rf.readLog("rex.log")
	if got := strings.Count(rexLog, "rpi new ops"); got != 1 {
		t.Errorf("expected exactly 1 'rpi new ops', got %d; rex.log:\n%s", got, rexLog)
	}
	assertContains(t, rexLog, "rpi window new -s session:remote-ops "+resp2.Name)
}

func TestLaunchWithSessionConcurrentSameName(t *testing.T) {
	t.Run("local session", func(t *testing.T) {
		f := newFixture(t)
		f.unsetEnv("REX_BLOCK")
		f.writeFixtureFile("rex-new-hold-local", "1")

		first := startLaunchAsync(t, f, f.repoDir, "First.\n", nil,
			"launch", "--host", "local", "--stage", "build", "--item", "first", "--session", "shared")
		waitForCondition(t, "first launch to reach session creation", func() bool {
			return strings.Count(f.readLog("rex.log"), "local new shared") >= 1
		})

		watcher := newLineWatcher("waiting for another launch to finish")
		second := startLaunchAsync(t, f, f.repoDir, "Second.\n", watcher,
			"launch", "--host", "local", "--stage", "build", "--item", "second", "--session", "shared")
		waitForSecondLaunchGate(t, second, watcher, func() string { return f.readLog("rex.log") }, "local new shared")
		if err := os.Remove(filepath.Join(f.root, "rex-new-hold-local")); err != nil {
			t.Fatalf("release session creation: %v", err)
		}

		for i, res := range []runResult{<-first, <-second} {
			if res.code != 0 {
				t.Fatalf("launch %d exit = %d, stderr:\n%s", i, res.code, res.stderr)
			}
			parseLaunchJSON(t, res.stdout)
		}
		rexLog := f.readLog("rex.log")
		assertContains(t, rexLog, "local ls --json")
		if got := strings.Count(rexLog, "local new shared"); got != 1 {
			t.Errorf("expected exactly 1 'local new shared', got %d; rex.log:\n%s", got, rexLog)
		}
		if got := strings.Count(rexLog, "window new -s session:remote-shared "); got != 2 {
			t.Errorf("expected 2 windows in session:remote-shared, got %d; rex.log:\n%s", got, rexLog)
		}
		if got := countRexSessions(t, f, "local", "shared"); got != 1 {
			t.Errorf("expected 1 session labelled shared, got %d", got)
		}
	})

	t.Run("remote subagents session", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.unsetEnv("REX_BLOCK")
		rf.writeFixtureFile("rex-new-hold-rpi", "1")

		first := startLaunchAsync(t, rf.fixture, rf.workRepo, "First remote.\n", nil,
			"launch", "--host", "rpi", "--stage", "build", "--item", "remote-first")
		waitForCondition(t, "first remote launch to reach session creation", func() bool {
			return strings.Count(rf.readLog("rex.log"), "rpi new subagents") >= 1
		})

		watcher := newLineWatcher("waiting for another launch to finish")
		second := startLaunchAsync(t, rf.fixture, rf.workRepo, "Second remote.\n", watcher,
			"launch", "--host", "rpi", "--stage", "build", "--item", "remote-second")
		waitForSecondLaunchGate(t, second, watcher, func() string { return rf.readLog("rex.log") }, "rpi new subagents")
		if err := os.Remove(filepath.Join(rf.root, "rex-new-hold-rpi")); err != nil {
			t.Fatalf("release session creation: %v", err)
		}

		for i, res := range []runResult{<-first, <-second} {
			if res.code != 0 {
				t.Fatalf("launch %d exit = %d, stderr:\n%s", i, res.code, res.stderr)
			}
			parseLaunchJSON(t, res.stdout)
		}
		rexLog := rf.readLog("rex.log")
		assertContains(t, rexLog, "rpi ls --json")
		if got := strings.Count(rexLog, "rpi new subagents"); got != 1 {
			t.Errorf("expected exactly 1 'rpi new subagents', got %d; rex.log:\n%s", got, rexLog)
		}
		if got := strings.Count(rexLog, "rpi window new -s session:remote-subagents "); got != 2 {
			t.Errorf("expected 2 windows in session:remote-subagents, got %d; rex.log:\n%s", got, rexLog)
		}
		if got := countRexSessions(t, rf.fixture, "rpi", "subagents"); got != 1 {
			t.Errorf("expected 1 session labelled subagents, got %d", got)
		}
	})
}

func TestLaunchWithSessionLocalEnsureSessionErrors(t *testing.T) {
	t.Run("new failure keeps rex detail", func(t *testing.T) {
		f := newFixture(t)
		f.unsetEnv("REX_BLOCK")
		f.writeFixtureFile("rex-new-fail-local", "1")
		_, stderr, code := f.runWithStdin("Work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "work")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot find or create the local Rex session 'work'")
		assertContains(t, stderr, "Error: no host named local")
		assertNotContains(t, stderr, "remote")
	})

	t.Run("ls failure keeps rex detail", func(t *testing.T) {
		f := newFixture(t)
		f.unsetEnv("REX_BLOCK")
		f.writeFixtureFile("rex-ls-fail-local", "1")
		_, stderr, code := f.runWithStdin("Work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "work")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot find or create the local Rex session 'work'")
		assertContains(t, stderr, "Error: no host named local")
		assertNotContains(t, stderr, "remote")
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "malformed ls json", raw: "{not json"},
		{name: "ls json without sessions", raw: `{"other":[]}`},
	} {
		t.Run(tc.name+" fails instead of creating a session", func(t *testing.T) {
			f := newFixture(t)
			f.unsetEnv("REX_BLOCK")
			f.writeFixtureFile("rex-sessions-local.json", tc.raw)
			_, stderr, code := f.runWithStdin("Work.\n",
				"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "work")
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, "cannot find or create the local Rex session 'work'")
			assertContains(t, stderr, "cannot parse rex ls --json output")
			assertNotContains(t, stderr, "remote")
			rexLog := f.readLog("rex.log")
			assertContains(t, rexLog, "local ls --json")
			assertNotContains(t, rexLog, "local new ")
		})
	}

	t.Run("unusable new output names local session", func(t *testing.T) {
		f := newFixture(t)
		f.unsetEnv("REX_BLOCK")
		writeExe(t, filepath.Join(f.binDir, "rex"), `#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
    case "$1" in
        --autostart=*) shift ;;
        *) break ;;
    esac
done
sub="${1:-}"
[ "$#" -gt 0 ] && shift
case "$sub" in
    ls) printf '{"sessions":[]}\n' ;;
    new) printf '{}\n' ;;
    *) exit 1 ;;
esac
`)
		_, stderr, code := f.runWithStdin("Work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "work")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot find or create the local Rex session 'work'")
		assertNotContains(t, stderr, "remote")
	})
}

func startLaunchAsync(t *testing.T, f *fixture, dir, stdin string, stderr *lineWatcher, args ...string) <-chan runResult {
	t.Helper()
	if stderr == nil {
		stderr = newLineWatcher("")
	}
	done := make(chan runResult, 1)
	cmd := exec.Command(binaryPath, append([]string{"subagent"}, args...)...)
	cmd.Dir = dir
	cmd.Env = f.buildEnv()
	cmd.Stdin = strings.NewReader(stdin)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = stderr
	p := startCmd(t, cmd)
	go func() {
		<-p.done
		code := 0
		if p.err != nil {
			if exitErr, ok := p.err.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		done <- runResult{outBuf.String(), stderr.String(), code}
	}()
	return done
}

func waitForSecondLaunchGate(t *testing.T, second <-chan runResult, watcher *lineWatcher, rexLog func() string, newCall string) {
	t.Helper()
	waitForCondition(t, "second launch to wait for the lock or create a session", func() bool {
		if strings.Contains(watcher.String(), "waiting for another launch to finish") || strings.Count(rexLog(), newCall) >= 2 {
			return true
		}
		select {
		case res := <-second:
			t.Fatalf("second launch exited before waiting for the lock or creating a session: exit %d; stderr:\n%s", res.code, res.stderr)
		default:
		}
		return false
	})
}

func countRexSessions(t *testing.T, f *fixture, server, label string) int {
	t.Helper()
	args := []string{}
	if server != "local" {
		args = append(args, "-S", server)
	}
	args = append(args, "ls", "--json")
	cmd := exec.Command(filepath.Join(f.binDir, "rex"), args...)
	cmd.Env = f.buildEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list rex sessions on %s: %v", server, err)
	}
	var payload struct {
		Sessions []struct {
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("parse rex sessions %q: %v", out, err)
	}
	count := 0
	for _, s := range payload.Sessions {
		if s.Label == label {
			count++
		}
	}
	return count
}

func TestLaunchWithSessionFailuresCreateNoSession(t *testing.T) {
	cases := []struct {
		name       string
		stdin      string
		args       []string
		setup      func(t *testing.T, f *fixture)
		wantStderr string
	}{
		{
			name:       "bad flags",
			stdin:      "Do work.\n",
			args:       []string{"launch", "--host", "local", "--stage", "build", "--session", "fresh"},
			wantStderr: "launch needs --item",
		},
		{
			name:       "session name starting with dash",
			stdin:      "Do work.\n",
			args:       []string{"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "-fresh"},
			wantStderr: `a --session value cannot start with "-"`,
		},
		{
			name:       "session name starting with dash via equals",
			stdin:      "Do work.\n",
			args:       []string{"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session=-fresh"},
			wantStderr: `a --session value cannot start with "-"`,
		},
		{
			name:       "empty brief",
			stdin:      " \n",
			args:       []string{"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "fresh"},
			wantStderr: "the brief on stdin is empty",
		},
		{
			name:  "missing skill",
			stdin: "Do work.\n",
			args:  []string{"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "fresh"},
			setup: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.RemoveAll(filepath.Join(f.home, ".agents", "skills", "tdd")); err != nil {
					t.Fatalf("remove tdd skill: %v", err)
				}
			},
			wantStderr: "skills not installed",
		},
		{
			name:  "failed preflight",
			stdin: "Do work.\n",
			args: []string{"launch", "--host", "local", "--stage", "build", "--item", "widget",
				"--harness", "agy", "--model", "gemini-4-neon-high", "--session", "fresh"},
			setup: func(t *testing.T, f *fixture) {
				t.Helper()
				f.writeFixtureFile("agy-usage", "Gemini Models\tWeekly Limit Remaining\t0%\t2026-12-12T21:54:19Z\n")
			},
			wantStderr: "harness preflight failed",
		},
		{
			name:  "failed worktree-setup",
			stdin: "Do work.\n",
			args:  []string{"launch", "--host", "local", "--stage", "build", "--item", "widget", "--session", "fresh"},
			setup: func(t *testing.T, f *fixture) {
				t.Helper()
				hook := filepath.Join(f.repoDir, ".agents", "worktree-setup")
				if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
					t.Fatalf("mkdir hook dir: %v", err)
				}
				if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 7\n"), 0o755); err != nil {
					t.Fatalf("write hook: %v", err)
				}
			},
			wantStderr: "worktree setup failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.unsetEnv("REX_BLOCK")
			if tc.setup != nil {
				tc.setup(t, f)
			}
			_, stderr, code := f.runWithStdin(tc.stdin, tc.args...)
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, tc.wantStderr)
			if rexLog := f.readLog("rex.log"); rexLog != "" {
				t.Fatalf("rex should not be called when launch fails before opening a window; log:\n%s", rexLog)
			}
		})
	}
}
