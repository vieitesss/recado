package launch_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func truePath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func commitFile(t *testing.T, dir, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s in %s: %v", name, dir, err)
	}
	gitOutput(t, dir, "add", name)
	gitOutput(t, dir, "-c", "user.email=subagent@test", "-c", "user.name=subagent", "commit", "-q", "-m", message)
	return gitOutput(t, dir, "rev-parse", "HEAD")
}

func TestLaunchRecordsBaseCommit(t *testing.T) {
	t.Run("local launch records cwd HEAD", func(t *testing.T) {
		f := newFixture(t)
		want := gitOutput(t, f.repoDir, "rev-parse", "HEAD")
		_, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-local")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := f.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want %q", got, want)
		}
	})

	t.Run("local launch with worktree cwd records that HEAD", func(t *testing.T) {
		f := newFixture(t)
		wt := filepath.Join(f.root, "worktree-base")
		gitOutput(t, f.repoDir, "worktree", "add", "-q", "-b", "base-work", wt)
		want := commitFile(t, wt, "work.txt", "work\n", "work commit")
		if mainHead := gitOutput(t, f.repoDir, "rev-parse", "HEAD"); mainHead == want {
			t.Fatalf("test setup failed: worktree HEAD equals main HEAD %s", mainHead)
		}
		_, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-wt", "--cwd", wt)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := f.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want worktree HEAD %q", got, want)
		}
	})

	t.Run("local launch outside a git checkout leaves base empty and still launches", func(t *testing.T) {
		f := newFixture(t)
		plain := filepath.Join(f.root, "plain")
		if err := os.MkdirAll(plain, 0o755); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := f.runWithStdin("Do work.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "base-plain", "--cwd", plain)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		if resp.Report == "" {
			t.Fatalf("expected a report path for non-git launch")
		}
		if got := f.onlyRecord().Base; got != "" {
			t.Fatalf("recorded base = %q, want empty", got)
		}
	})

	t.Run("remote launch records local cwd HEAD", func(t *testing.T) {
		rf := newRemoteFixture(t)
		want := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
		launchRemoteForReturn(t, rf, "base-remote")
		if got := rf.onlyRecord().Base; got != want {
			t.Fatalf("recorded base = %q, want %q", got, want)
		}
	})
}

func writeReport(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir report dir: %v", err)
	}
	content := ""
	for _, line := range lines {
		content += line + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write report: %v", err)
	}
}

func newCheckFixture(t *testing.T) (*fixture, string, string, stateRecord) {
	t.Helper()
	f := newFixture(t)
	base := gitOutput(t, f.repoDir, "rev-parse", "HEAD")
	wt := filepath.Join(f.root, "subagent-wt")
	gitOutput(t, f.repoDir, "worktree", "add", "-q", "-b", "subagent-work", wt, base)
	report := filepath.Join(f.repoDir, ".agents", "reports", "widget-build.md")
	rec := stateRecord{
		Window:    "win-check",
		Block:     "blk-check",
		Name:      "subagent-build-widget",
		Stage:     "build",
		Item:      "widget",
		Caller:    "recado://local/manager",
		CWD:       wt,
		Host:      "local",
		Report:    report,
		Base:      base,
		BriefRead: true,
	}
	return f, base, wt, rec
}

func TestCheckLocalEvidenceAndPassingGate(t *testing.T) {
	f, _, wt, rec := newCheckFixture(t)
	commitFile(t, wt, "work.txt", "work\n", "add widget work")
	lines := make([]string, 0, 15)
	for i := 1; i <= 15; i++ {
		lines = append(lines, fmt.Sprintf("report line %02d", i))
	}
	writeReport(t, rec.Report, lines...)
	f.seedRecord("", rec)

	stdout, stderr, code := f.run("check", rec.Name, "--", truePath(t))
	if code != 0 {
		t.Fatalf("check exit = %d, want 0; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}
	assertContains(t, stdout, "== report ==\nreport line 01\n")
	assertContains(t, stdout, "report line 12\n")
	assertNotContains(t, stdout, "report line 13")
	assertContains(t, stdout, "== commits ==\n")
	assertContains(t, stdout, "add widget work")
	assertContains(t, stdout, "== diff stat ==\n")
	assertContains(t, stdout, "work.txt")
	assertNotContains(t, stdout, "uncommitted")
	assertContains(t, stdout, "== gate ==\ngate: passed\n")
	if !(strings.Index(stdout, "== report ==") < strings.Index(stdout, "== commits ==") &&
		strings.Index(stdout, "== commits ==") < strings.Index(stdout, "== diff stat ==") &&
		strings.Index(stdout, "== diff stat ==") < strings.Index(stdout, "== gate ==")) {
		t.Fatalf("sections out of order:\n%s", stdout)
	}
	logPath := strings.TrimSuffix(rec.Report, ".md") + "-gate.log"
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("passing gate should not keep log %s: err=%v", logPath, err)
	}
}

func TestCheckResolvesTargetAndBaseOverride(t *testing.T) {
	f, _, wt, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	first := commitFile(t, wt, "first.txt", "first\n", "first work")
	commitFile(t, wt, "second.txt", "second\n", "second work")
	f.seedRecord("", rec)

	for _, target := range []string{rec.Window, rec.Name} {
		stdout, stderr, code := f.run("check", target, "--base", first)
		if code != 0 {
			t.Fatalf("check %s exit = %d, stderr:\n%s", target, code, stderr)
		}
		assertContains(t, stdout, "second work")
		assertNotContains(t, stdout, "first work")
		assertContains(t, stdout, "second.txt")
		assertNotContains(t, stdout, "first.txt")
	}

	stdout, stderr, code := f.run("check", rec.Name)
	if code != 0 {
		t.Fatalf("check with recorded base exit = %d, stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "first work")
	assertContains(t, stdout, "second work")
	assertContains(t, stdout, "first.txt")
	assertContains(t, stdout, "second.txt")
}

func TestCheckOldRecordWithoutBaseAsksForBase(t *testing.T) {
	f, base, _, rec := newCheckFixture(t)
	rec.Base = ""
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)

	_, stderr, code := f.run("check", rec.Name)
	if code == 0 {
		t.Fatalf("expected non-zero exit without a base")
	}
	assertContains(t, stderr, "pass --base REF")

	stdout, stderr, code := f.run("check", rec.Name, "--base", base)
	if code != 0 {
		t.Fatalf("old record with --base exit = %d, stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "gate: not run")
}

func TestCheckNoCommitsOmitsDiffStat(t *testing.T) {
	f, _, _, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)

	stdout, stderr, code := f.run("check", rec.Name)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "== commits ==\nno commits\n")
	assertNotContains(t, stdout, "== diff stat ==")
	assertContains(t, stdout, "gate: not run")
	logPath := strings.TrimSuffix(rec.Report, ".md") + "-gate.log"
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("no gate command should not create log %s: err=%v", logPath, err)
	}
}

func TestCheckUncommittedWarningStillRunsGate(t *testing.T) {
	f, _, wt, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	commitFile(t, wt, "tracked.txt", "one\n", "tracked file")
	if err := os.WriteFile(filepath.Join(wt, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.root, "gate-ran")
	gate := filepath.Join(f.root, "gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' > %q\n", marker))
	f.seedRecord("", rec)

	stdout, stderr, code := f.run("check", rec.Name, "--", gate)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s", code, stderr)
	}
	assertContains(t, stdout, "== uncommitted (warning) ==\n")
	assertContains(t, stdout, " M tracked.txt")
	assertContains(t, stdout, "?? untracked.txt")
	assertContains(t, stdout, "gate: passed")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("gate did not run despite uncommitted files: %v", err)
	}
}

func TestCheckGateFailureShowsExitCodeLast40AndLog(t *testing.T) {
	f, _, _, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)
	script := `i=1
while [ "$i" -le 60 ]; do echo "gate line $i"; i=$((i+1)); done
echo "gate stderr tail" >&2
exit 7`
	stdout, stderr, code := f.run("check", rec.Name, "--", "/bin/sh", "-c", script)
	if code == 0 {
		t.Fatalf("expected non-zero exit for failing gate")
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr:\n%s", stderr)
	}
	assertContains(t, stdout, "gate: failed (exit 7)")
	assertNotContains(t, stdout, "gate line 1\n")
	assertNotContains(t, stdout, "gate line 21\n")
	assertContains(t, stdout, "gate line 22\n")
	assertContains(t, stdout, "gate line 60")
	assertContains(t, stdout, "gate stderr tail")
	logPath := strings.TrimSuffix(rec.Report, ".md") + "-gate.log"
	assertContains(t, stdout, "gate log: "+logPath)
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read full gate log: %v", err)
	}
	assertContains(t, string(data), "gate line 1\n")
	assertContains(t, string(data), "gate line 60\n")
	assertContains(t, string(data), "gate stderr tail")
}

func TestCheckGateRunsArgvInWorktreeWithoutShell(t *testing.T) {
	f, _, wt, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)
	record := filepath.Join(f.root, "gate-args")
	gate := filepath.Join(f.root, "gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
printf 'pwd=%%s\n' "$PWD" > %q
printf 'argc=%%s\n' "$#" >> %q
for arg in "$@"; do printf 'arg=%%s\n' "$arg" >> %q; done
`, record, record, record))

	stdout, stderr, code := f.run("check", rec.Name, "--", gate, "a b", "$HOME", "; echo injected")
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("read gate args record: %v", err)
	}
	got := string(data)
	wantPWD, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, got, "pwd="+wantPWD)
	assertContains(t, got, "argc=3")
	assertContains(t, got, "arg=a b")
	assertContains(t, got, "arg=$HOME")
	assertContains(t, got, "arg=; echo injected")
}

func TestCheckEvidenceErrors(t *testing.T) {
	t.Run("missing report", func(t *testing.T) {
		f, _, _, rec := newCheckFixture(t)
		rec.Report = filepath.Join(f.root, "missing-report.md")
		f.seedRecord("", rec)
		_, stderr, code := f.run("check", rec.Name)
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "missing report")
		assertContains(t, stderr, rec.Report)
	})

	t.Run("empty report", func(t *testing.T) {
		f, _, _, rec := newCheckFixture(t)
		if err := os.MkdirAll(filepath.Dir(rec.Report), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rec.Report, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		f.seedRecord("", rec)
		_, stderr, code := f.run("check", rec.Name)
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "empty report")
		assertContains(t, stderr, rec.Report)
	})

	t.Run("missing worktree", func(t *testing.T) {
		f, _, _, rec := newCheckFixture(t)
		writeReport(t, rec.Report, "report body")
		rec.CWD = filepath.Join(f.root, "gone-worktree")
		f.seedRecord("", rec)
		_, stderr, code := f.run("check", rec.Name)
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "missing worktree")
		assertContains(t, stderr, rec.CWD)
	})

	t.Run("bad base", func(t *testing.T) {
		f, _, _, rec := newCheckFixture(t)
		writeReport(t, rec.Report, "report body")
		f.seedRecord("", rec)
		_, stderr, code := f.run("check", rec.Name, "--base", "no-such-base")
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "bad base no-such-base")
	})
}

func TestCheckRemoteFetchesAndPrintsEvidence(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	tip := commitRemoteFile(t, rf.remoteWorktree(rec.Name), "remote-work.txt", "remote work\n")
	writeRemoteReport(t, rec.RemoteReport, "Remote report body\n")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", truePath(t))
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stderr, "[subagent] copied report to "+rec.Report)
	assertNotContains(t, stdout, "[subagent]")
	assertContains(t, stdout, "== report ==\nRemote report body\n")
	assertContains(t, stdout, "== commits ==\n")
	assertContains(t, stdout, "change remote-work.txt")
	assertContains(t, stdout, "== diff stat ==\n")
	assertContains(t, stdout, "remote-work.txt")
	assertContains(t, stdout, "== gate ==\ngate: passed\n")
	if !(strings.Index(stdout, "== report ==") < strings.Index(stdout, "== commits ==") &&
		strings.Index(stdout, "== commits ==") < strings.Index(stdout, "== diff stat ==") &&
		strings.Index(stdout, "== diff stat ==") < strings.Index(stdout, "== gate ==")) {
		t.Fatalf("sections out of order:\n%s", stdout)
	}
	if got := gitOutput(t, rf.workRepo, "rev-parse", "refs/heads/"+rec.Name); got != tip {
		t.Fatalf("local branch tip = %s, want %s", got, tip)
	}
	data, err := os.ReadFile(rec.Report)
	if err != nil {
		t.Fatalf("read local report: %v", err)
	}
	if string(data) != "Remote report body\n" {
		t.Fatalf("local report = %q", data)
	}
	logPath := strings.TrimSuffix(rec.Report, ".md") + "-gate.log"
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("passing remote gate should not keep log %s: err=%v", logPath, err)
	}
}

func TestCheckSignalStopsGateAndChildren(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{name: "SIGINT", sig: syscall.SIGINT},
		{name: "SIGTERM", sig: syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _, rec := newCheckFixture(t)
			writeReport(t, rec.Report, "report body")
			f.seedRecord("", rec)
			gatePID := filepath.Join(f.root, "gate.pid")
			childPID := filepath.Join(f.root, "gate-child.pid")
			gate := filepath.Join(f.root, "slow-gate.sh")
			writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
echo $$ > %q
sleep 120 &
echo $! > %q
wait
`, gatePID, childPID))

			cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
			cmd.Dir = f.repoDir
			cmd.Env = f.buildEnv()
			proc := startCmd(t, cmd)
			gatePid := waitForPIDFile(t, gatePID)
			childPid := waitForPIDFile(t, childPID)
			registerPIDCleanup(t, gatePid)
			registerPIDCleanup(t, childPid)
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("signal check: %v", err)
			}
			if err := proc.wait(); err == nil {
				t.Fatalf("expected check to exit non-zero after %s", tc.name)
			}
			waitForCondition(t, "gate and child stopped", func() bool {
				return !pidAlive(gatePid) && !pidAlive(childPid)
			})
		})
	}
}

func TestCheckArgumentValidationAndHelp(t *testing.T) {
	f := newFixture(t)
	helpOut, helpErr, code := f.run("check", "--help")
	if code != 0 {
		t.Fatalf("check --help exit = %d, stderr:\n%s", code, helpErr)
	}
	assertContains(t, helpOut, "recado subagent check NAME|WINDOW [--base REF] [-- GATE COMMAND...]")
	assertContains(t, helpOut, "--base REF")
	assertNotContains(t, helpOut, "not supported yet")

	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing target", args: []string{"check"}, want: "check needs a NAME or WINDOW"},
		{name: "unknown option", args: []string{"check", "name", "--bogus"}, want: "check: unexpected option: --bogus"},
		{name: "base missing value", args: []string{"check", "name", "--base"}, want: "check: --base needs a REF"},
		{name: "base empty", args: []string{"check", "name", "--base="}, want: "check: --base needs a REF"},
		{name: "extra argument", args: []string{"check", "name", "extra"}, want: "check: unexpected argument: extra"},
		{name: "unknown target", args: []string{"check", "no-such-name"}, want: "no Subagent or window named no-such-name"},
	}
	for _, tc := range cases {
		_, stderr, code := f.run(tc.args...)
		if code == 0 {
			t.Fatalf("%s: expected non-zero exit", tc.name)
		}
		assertContains(t, stderr, tc.want)
	}
}

func TestCheckDiffStatUsesThreeDotsWhenBaseBranchMoved(t *testing.T) {
	f, _, wt, rec := newCheckFixture(t)
	commitFile(t, wt, "branch-work.txt", "branch\n", "branch work")
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)

	baseBranch := gitOutput(t, f.repoDir, "symbolic-ref", "--short", "HEAD")
	commitFile(t, f.repoDir, "main-added.txt", "main\n", "main moved")

	stdout, stderr, code := f.run("check", rec.Name, "--base", baseBranch)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "branch-work.txt")
	assertNotContains(t, stdout, "main-added.txt")
	assertContains(t, stdout, "branch work")
	assertNotContains(t, stdout, "main moved")
}

func TestCheckRemoteDiffStatUsesThreeDotsWhenBaseBranchMoved(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	commitRemoteFile(t, rf.remoteWorktree(rec.Name), "branch-work.txt", "branch\n")
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	baseBranch := gitOutput(t, rf.workRepo, "symbolic-ref", "--short", "HEAD")
	commitFile(t, rf.workRepo, "main-added.txt", "main\n", "main moved")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--base", baseBranch)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "branch-work.txt")
	assertNotContains(t, stdout, "main-added.txt")
	assertContains(t, stdout, "change branch-work.txt")
	assertNotContains(t, stdout, "main moved")
}

func TestCheckRemoteFetchFailureRunsNoGate(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	base := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
	localWT := filepath.Join(rf.home, "local-diverged-check")
	gitOutput(t, rf.workRepo, "worktree", "add", "-q", "-b", rec.Name, localWT, base)
	commitRemoteFile(t, localWT, "local.txt", "local work\n")
	gitOutput(t, rf.workRepo, "worktree", "remove", localWT)
	commitRemoteFile(t, rf.remoteWorktree(rec.Name), "remote.txt", "remote work\n")
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	marker := filepath.Join(rf.root, "gate-ran")
	gate := filepath.Join(rf.root, "remote-fetch-fail-gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' > %q\n", marker))

	_, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
	if code == 0 {
		t.Fatalf("expected non-zero exit for failed fetch")
	}
	assertContains(t, stderr, "has diverged")
	assertContains(t, stderr, "refusing to force-update it")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran after fetch failure: err=%v", err)
	}
}

func TestCheckRemoteUncommittedReadsHostAndStillRunsGate(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	wt := rf.remoteWorktree(rec.Name)
	commitRemoteFile(t, wt, "tracked.txt", "one\n")
	if err := os.WriteFile(filepath.Join(wt, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rf.workRepo, "local-only-untracked.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	marker := filepath.Join(rf.root, "gate-ran")
	gate := filepath.Join(rf.root, "remote-dirty-gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' > %q\n", marker))

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "== uncommitted (warning) ==\n")
	assertContains(t, stdout, " M tracked.txt")
	assertContains(t, stdout, "?? untracked.txt")
	assertNotContains(t, stdout, "local-only-untracked.txt")
	assertContains(t, stdout, "gate: passed")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("gate did not run despite uncommitted files: %v", err)
	}
}

func TestCheckRemoteGateRunsArgvInWorktreeWithRemotePATH(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	record := filepath.Join(rf.root, "remote-gate-args")
	gate := filepath.Join(rf.root, "remote-gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
printf 'pwd=%%s\n' "$PWD" > %q
printf 'argc=%%s\n' "$#" >> %q
for arg in "$@"; do printf 'arg=%%s\n' "$arg" >> %q; done
printf 'mise=%%s\n' "$(command -v mise)" >> %q
`, record, record, record, record))

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--",
		gate, "a b", "$HOME", "it's 'quoted'", "; echo injected")
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("read gate args record: %v", err)
	}
	got := string(data)
	wantPWD, err := filepath.EvalSymlinks(rec.CWD)
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, got, "pwd="+wantPWD)
	assertContains(t, got, "argc=4")
	assertContains(t, got, "arg=a b")
	assertContains(t, got, "arg=$HOME")
	assertContains(t, got, "arg=it's 'quoted'")
	assertContains(t, got, "arg=; echo injected")
	assertContains(t, got, "mise="+filepath.Join(rf.remoteBinDir, "mise"))
}

func TestCheckRemoteGateFailureShowsExitCodeLast40AndLog(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	script := `i=1
while [ "$i" -le 60 ]; do echo "gate line $i"; i=$((i+1)); done
echo "gate stderr tail" >&2
exit 7`
	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", "/bin/sh", "-c", script)
	if code != 1 {
		t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "gate: failed (exit 7)")
	assertNotContains(t, stdout, "gate line 1\n")
	assertNotContains(t, stdout, "gate line 21\n")
	assertContains(t, stdout, "gate line 22\n")
	assertContains(t, stdout, "gate line 60")
	assertContains(t, stdout, "gate stderr tail")
	logPath := strings.TrimSuffix(rec.Report, ".md") + "-gate.log"
	assertContains(t, stdout, "gate log: "+logPath)
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read full gate log: %v", err)
	}
	assertContains(t, string(data), "gate line 1\n")
	assertContains(t, string(data), "gate line 60\n")
	assertContains(t, string(data), "gate stderr tail")
}

func TestCheckRemoteSSHFailureIsErrorNotGateFailure(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	sshPath := filepath.Join(rf.binDir, "ssh")
	orig, err := os.ReadFile(sshPath)
	if err != nil {
		t.Fatal(err)
	}
	marker := "gate-ssh-failure-marker"
	writeExe(t, sshPath, "#!/bin/sh\ncase \"$*\" in *"+marker+"*) printf 'ssh: connect to host pi-ssh port 22: Connection refused\\n' >&2; exit 255 ;; esac\n"+
		strings.TrimPrefix(string(orig), "#!/bin/sh\n"))
	gate := filepath.Join(rf.root, marker)

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
	if code != 1 {
		t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stderr, "ssh rpi failed while running the gate")
	assertContains(t, stderr, "Connection refused")
	assertContains(t, stderr, "the gate may still be running on rpi")
	assertNotContains(t, stdout, "gate: failed")
	assertNotContains(t, stdout, "gate: passed")
}

func TestCheckRemoteMissingWorktreeOrReport(t *testing.T) {
	t.Run("no report on Host despite stale local report", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		commitRemoteFile(t, rf.remoteWorktree(rec.Name), "remote.txt", "remote work\n")
		writeReport(t, rec.Report, "stale local report")
		marker := filepath.Join(rf.root, "gate-ran")
		gate := filepath.Join(rf.root, "remote-missing-report-gate.sh")
		writeExe(t, gate, fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' > %q\n", marker))

		stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
		if code != 1 {
			t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
		}
		assertContains(t, stderr, "missing report")
		assertContains(t, stderr, "rpi")
		assertNotContains(t, stdout, "stale local report")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("gate ran without a report: err=%v", err)
		}
	})

	t.Run("missing worktree on Host", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
		gitOutput(t, remoteRepoPath(rf), "worktree", "remove", "--force", rec.CWD)
		marker := filepath.Join(rf.root, "gate-ran")
		gate := filepath.Join(rf.root, "remote-missing-worktree-gate.sh")
		writeExe(t, gate, fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' > %q\n", marker))

		stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
		if code != 1 {
			t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
		}
		assertContains(t, stderr, "missing worktree")
		assertContains(t, stderr, "rpi")
		assertContains(t, stderr, rec.CWD)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("gate ran without a worktree: err=%v", err)
		}
	})
}

func TestCheckRemoteSignalStopsGateAndChildren(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{name: "SIGINT", sig: syscall.SIGINT},
		{name: "SIGTERM", sig: syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := newRemoteFixture(t)
			launchRemoteForReturn(t, rf, "widget")
			rec := rf.onlyRecord()
			writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
			gatePID := filepath.Join(rf.root, "remote-gate.pid")
			childPID := filepath.Join(rf.root, "remote-gate-child.pid")
			gate := filepath.Join(rf.root, "slow-remote-gate.sh")
			writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
echo $$ > %q
sleep 120 &
echo $! > %q
wait
`, gatePID, childPID))

			cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
			cmd.Dir = rf.workRepo
			cmd.Env = rf.buildEnv()
			proc := startCmd(t, cmd)
			gatePid := waitForPIDFile(t, gatePID)
			childPid := waitForPIDFile(t, childPID)
			registerPIDCleanup(t, gatePid)
			registerPIDCleanup(t, childPid)
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatalf("signal check: %v", err)
			}
			if err := proc.wait(); err == nil {
				t.Fatalf("expected check to exit non-zero after %s", tc.name)
			}
			waitForCondition(t, "remote gate and child stopped", func() bool {
				return !pidAlive(gatePid) && !pidAlive(childPid)
			})
			assertNoRemoteGateTemps(t, rf)
		})
	}
}

func patchSSHStub(t *testing.T, rf *remoteFixture, old, replacement string) {
	t.Helper()
	path := filepath.Join(rf.binDir, "ssh")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ssh stub: %v", err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("ssh stub does not contain %q", old)
	}
	writeExe(t, path, strings.Replace(string(data), old, replacement, 1))
}

func assertNoRemoteGateTemps(t *testing.T, rf *remoteFixture) {
	t.Helper()
	entries, err := os.ReadDir(rf.tmpDir)
	if err != nil {
		t.Fatalf("readdir tmp: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "recado-check-") {
			t.Fatalf("leftover remote gate temp file on host: %s", entry.Name())
		}
	}
}

func TestCheckRemoteKilledSSHClientStopsGate(t *testing.T) {
	rf := newRemoteFixture(t)
	transport := filepath.Join(rf.root, "transport.fifo")
	sshPID := filepath.Join(rf.root, "ssh-client.pid")
	if err := syscall.Mkfifo(transport, 0o600); err != nil {
		t.Fatalf("mkfifo transport: %v", err)
	}
	patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, fmt.Sprintf(`case "$*" in
  *__RECADO_GATE_EXIT__*)
    printf '%%s\n' "$$" > %q
    /bin/sh -c "$*" < %q >/dev/null 2>&1 &
    remote=$!
    exec 9>%q
    wait "$remote" ;;
  *) exec /bin/sh -c "$*" ;;
esac`, sshPID, transport, transport))
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "drop-gate.pid")
	childPID := filepath.Join(rf.root, "drop-child.pid")
	gate := filepath.Join(rf.root, "drop-gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
echo $$ > %q
sleep 120 &
echo $! > %q
wait
`, gatePID, childPID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFile(t, gatePID)
	childPid := waitForPIDFile(t, childPID)
	registerPIDCleanup(t, gatePid)
	registerPIDCleanup(t, childPid)
	sshPid := waitForPIDFile(t, sshPID)
	if err := syscall.Kill(sshPid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill ssh client: %v", err)
	}
	if err := proc.wait(); err == nil {
		t.Fatalf("expected check to fail after the ssh client died")
	}
	assertContains(t, stderr.String(), "failed while running the gate")
	waitForCondition(t, "dropped connection stops gate and child", func() bool {
		return !pidAlive(gatePid) && !pidAlive(childPid)
	})
}

func TestCheckRemoteGateIgnoringSIGTERMIsKilled(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "ignore-term-gate.pid")
	childPID := filepath.Join(rf.root, "ignore-term-child.pid")
	gate := filepath.Join(rf.root, "ignore-term-gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
trap '' TERM
echo $$ > %q
sleep 120 &
echo $! > %q
wait
`, gatePID, childPID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFile(t, gatePID)
	childPid := waitForPIDFile(t, childPID)
	registerPIDCleanup(t, gatePid)
	registerPIDCleanup(t, childPid)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal check: %v", err)
	}
	if err := proc.wait(); err == nil {
		t.Fatalf("expected check to exit non-zero after SIGTERM")
	}
	assertContains(t, stderr.String(), "check interrupted; gate stopped")
	assertNotContains(t, stderr.String(), "timed out")
	waitForCondition(t, "SIGTERM-ignoring gate and child stopped", func() bool {
		return !pidAlive(gatePid) && !pidAlive(childPid)
	})
}

const gateTestDeadline = 15 * time.Second

func waitForConditionWithin(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(gateTestDeadline)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", gateTestDeadline, desc)
}

func waitForPIDFileWithin(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitForConditionWithin(t, "pidfile "+path, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || n <= 0 {
			return false
		}
		pid = n
		return true
	})
	return pid
}

func waitDoneWithin(t *testing.T, done <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(gateTestDeadline):
		t.Fatalf("timed out after %s waiting for %s", gateTestDeadline, desc)
	}
}

func TestCheckRemoteOrphanedChildIgnoringSIGTERMIsKilled(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "orphan-gate.pid")
	childPID := filepath.Join(rf.root, "orphan-child.pid")
	gate := filepath.Join(rf.root, "orphan-gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
echo $$ > %q
(trap '' TERM; exec sleep 120) &
echo $! > %q
wait
`, gatePID, childPID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFileWithin(t, gatePID)
	childPid := waitForPIDFileWithin(t, childPID)
	registerPIDCleanup(t, gatePid)
	registerPIDCleanup(t, childPid)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal check: %v", err)
	}
	waitDoneWithin(t, proc.done, "check after SIGTERM")
	if proc.err == nil {
		t.Fatalf("expected check to exit non-zero after SIGTERM")
	}
	assertContains(t, stderr.String(), "check interrupted; gate stopped")
	waitForConditionWithin(t, "orphaned SIGTERM-ignoring child stopped", func() bool {
		return !pidAlive(childPid)
	})
}

func TestCheckRemoteGateReadingStdinGetsEmptyInput(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skipf("zsh is not installed; skipping stdin redirection guard: %v", err)
	}
	rf := newRemoteFixture(t)
	patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, fmt.Sprintf(`case "$*" in
  *__RECADO_GATE_EXIT__*)
    rest=${*#/bin/sh -c }
    eval "set -- $rest"
    exec %s -c "$1" ;;
  *) exec /bin/sh -c "$*" ;;
esac`, zsh))
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "stdin-gate.pid")
	gate := filepath.Join(rf.root, "stdin-gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec cat\n", gatePID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFileWithin(t, gatePID)
	registerPIDCleanup(t, gatePid)
	waitDoneWithin(t, proc.done, "check with a gate that reads stdin")
	if proc.err != nil {
		t.Fatalf("check exit = %v, stderr:\n%s\nstdout:\n%s", proc.err, stderr.String(), stdout.String())
	}
	assertContains(t, stdout.String(), "gate: passed")
}

func TestCheckRemoteGateRunsWithFd3Closed(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gate := filepath.Join(rf.root, "fd3-gate.sh")
	writeExe(t, gate, `#!/bin/sh
if (: <&3) 2>/dev/null; then
  echo "fd 3 is open" >&2
  exit 9
fi
`)

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "gate: passed")
}

func TestCheckRemoteNormalRunLeavesNoWatcher(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gate := filepath.Join(rf.root, "normal-watcher-gate.sh")
	writeExe(t, gate, "#!/bin/sh\nexit 0\n")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", gate)
	if code != 0 {
		t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "gate: passed")
	waitForCondition(t, "no watcher process left", func() bool {
		out, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "args=").Output()
		return err == nil && !strings.Contains(string(out), gate)
	})
}

func TestCheckRemoteSignalStopsGateUnderZshLoginShell(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skipf("zsh is not installed; skipping zsh login shell regression: %v", err)
	}
	rf := newRemoteFixture(t)
	patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, "exec "+zsh+` -c "$*"`)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "zsh-gate.pid")
	childPID := filepath.Join(rf.root, "zsh-gate-child.pid")
	gate := filepath.Join(rf.root, "slow-zsh-gate.sh")
	writeExe(t, gate, fmt.Sprintf(`#!/bin/sh
echo $$ > %q
sleep 120 &
echo $! > %q
wait
`, gatePID, childPID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFile(t, gatePID)
	childPid := waitForPIDFile(t, childPID)
	registerPIDCleanup(t, gatePid)
	registerPIDCleanup(t, childPid)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal check: %v", err)
	}
	if err := proc.wait(); err == nil {
		t.Fatalf("expected check to exit non-zero after SIGTERM")
	}
	assertContains(t, stderr.String(), "check interrupted; gate stopped")
	assertNotContains(t, stderr.String(), "timed out")
	waitForCondition(t, "zsh remote gate and child stopped", func() bool {
		return !pidAlive(gatePid) && !pidAlive(childPid)
	})
	assertNoRemoteGateTemps(t, rf)
}

func TestCheckRemoteGateScriptsRunUnderExplicitSh(t *testing.T) {
	guard := `case "$*" in
  *__RECADO_GATE_EXIT__*)
    case "$*" in
      "/bin/sh -c "*) ;;
      *) printf 'gate script not run under /bin/sh\n' >&2; exit 96 ;;
    esac
    ;;
esac
exec /bin/sh -c "$*"`

	t.Run("passing gate", func(t *testing.T) {
		rf := newRemoteFixture(t)
		patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, guard)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

		stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", truePath(t))
		if code != 0 {
			t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
		}
		assertContains(t, stdout, "gate: passed")
		assertNoRemoteGateTemps(t, rf)
	})

	t.Run("interrupt", func(t *testing.T) {
		rf := newRemoteFixture(t)
		patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, guard)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
		gatePID := filepath.Join(rf.root, "sh-gate.pid")
		gate := filepath.Join(rf.root, "slow-sh-gate.sh")
		writeExe(t, gate, fmt.Sprintf("#!/bin/sh\necho $$ > %q\nsleep 120\n", gatePID))

		cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		proc := startCmd(t, cmd)
		var gatePid int
		waitForCondition(t, "gate pidfile", func() bool {
			data, err := os.ReadFile(gatePID)
			if err == nil {
				_, scanErr := fmt.Sscan(strings.TrimSpace(string(data)), &gatePid)
				return scanErr == nil && gatePid > 0
			}
			select {
			case <-proc.done:
				t.Fatalf("check exited before gate started: %v; stderr:\n%s", proc.err, stderr.String())
			default:
			}
			return false
		})
		registerPIDCleanup(t, gatePid)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal check: %v", err)
		}
		if err := proc.wait(); err == nil {
			t.Fatalf("expected check to exit non-zero after SIGTERM")
		}
		assertContains(t, stderr.String(), "check interrupted; gate stopped")
		assertNotContains(t, stderr.String(), "gate script not run under /bin/sh")
		waitForCondition(t, "remote gate stopped", func() bool { return !pidAlive(gatePid) })
		assertNoRemoteGateTemps(t, rf)
	})
}

func TestCheckRemoteSignalBeforeGateStartsLeavesNothingRunning(t *testing.T) {
	rf := newRemoteFixture(t)
	trigger := filepath.Join(rf.root, "delayed-gate-ssh-started")
	delay := fmt.Sprintf(`case "$*" in
  *__RECADO_GATE_EXIT__*)
    printf 'started\n' > %q
    sleep 1.5 ;;
esac
exec /bin/sh -c "$*"`, trigger)
	patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, delay)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "delayed-gate.pid")
	gate := filepath.Join(rf.root, "delayed-gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec sleep 120\n", gatePID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	waitForFile(t, trigger)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal check: %v", err)
	}
	if err := proc.wait(); err == nil {
		t.Fatalf("expected check to exit non-zero after SIGTERM")
	}
	assertContains(t, stderr.String(), "check interrupted; gate stopped")
	assertNotContains(t, stderr.String(), "timed out")
	if data, err := os.ReadFile(gatePID); err == nil {
		var pid int
		if _, scanErr := fmt.Sscan(strings.TrimSpace(string(data)), &pid); scanErr == nil && pid > 0 {
			registerPIDCleanup(t, pid)
			waitForCondition(t, "late gate stopped", func() bool { return !pidAlive(pid) })
		}
	}
	assertNoRemoteGateTemps(t, rf)
}

func TestCheckRemoteGateExit255IsGateFailureNotSSHError(t *testing.T) {
	rf := newRemoteFixture(t)
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")

	stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", "/bin/sh", "-c", "exit 255")
	if code != 1 {
		t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "gate: failed (exit 255)")
	assertNotContains(t, stderr, "failed while running the gate")
	assertNotContains(t, stdout, "gate: passed")
	assertNoRemoteGateTemps(t, rf)
}

func TestCheckRemoteStopTimeoutSaysGateMayStillBeRunning(t *testing.T) {
	rf := newRemoteFixture(t)
	hold := filepath.Join(rf.root, "hold-stdin.fifo")
	release := newFIFOHold(t, hold)
	patchSSHStub(t, rf, `exec /bin/sh -c "$*"`, fmt.Sprintf(`case "$*" in
  *__RECADO_GATE_EXIT__*)
    exec /bin/sh -c "$*" < %q ;;
  *) exec /bin/sh -c "$*" ;;
esac`, hold))
	launchRemoteForReturn(t, rf, "widget")
	rec := rf.onlyRecord()
	writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
	gatePID := filepath.Join(rf.root, "stop-fail-gate.pid")
	gate := filepath.Join(rf.root, "stop-fail-gate.sh")
	writeExe(t, gate, fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec sleep 120\n", gatePID))

	cmd := exec.Command(binaryPath, "subagent", "check", rec.Name, "--", gate)
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd)
	gatePid := waitForPIDFile(t, gatePID)
	registerPIDCleanup(t, gatePid)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal check: %v", err)
	}
	if err := proc.wait(); err == nil {
		t.Fatalf("expected check to exit non-zero after SIGTERM")
	}
	assertContains(t, stderr.String(), "timed out waiting for the gate to stop")
	assertContains(t, stderr.String(), "the gate may still be running on rpi")
	if !pidAlive(gatePid) {
		t.Fatalf("expected gate to still run when the stop is unconfirmed")
	}
	release()
	waitForCondition(t, "gate stopped after held stdin closed", func() bool { return !pidAlive(gatePid) })
}

func TestCheckLocalGateKilledBySignalReports128PlusSignal(t *testing.T) {
	f, _, _, rec := newCheckFixture(t)
	writeReport(t, rec.Report, "report body")
	f.seedRecord("", rec)
	gate := filepath.Join(f.root, "signal-gate.sh")
	writeExe(t, gate, "#!/bin/sh\nkill -KILL $$\n")

	stdout, stderr, code := f.run("check", rec.Name, "--", gate)
	if code != 1 {
		t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
	}
	assertContains(t, stdout, "gate: failed (exit 137)")
}

func TestCheckRemoteGateLeavesNoHostTempFiles(t *testing.T) {
	t.Run("passing", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
		stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", truePath(t))
		if code != 0 {
			t.Fatalf("check exit = %d, stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
		}
		assertNoRemoteGateTemps(t, rf)
	})

	t.Run("failing", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		writeRemoteReport(t, rec.RemoteReport, "Remote report.\n")
		stdout, stderr, code := rf.runInDir(rf.workRepo, "", "check", rec.Name, "--", "/bin/sh", "-c", "exit 7")
		if code != 1 {
			t.Fatalf("check exit = %d, want 1; stderr:\n%s\nstdout:\n%s", code, stderr, stdout)
		}
		assertContains(t, stdout, "gate: failed (exit 7)")
		assertNoRemoteGateTemps(t, rf)
	})
}
