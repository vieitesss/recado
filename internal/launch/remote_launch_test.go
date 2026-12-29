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

	"github.com/vieitesss/recado/internal/envelope"
)

type remoteFixture struct {
	*fixture
	remoteHome   string
	remoteBinDir string
	workRepo     string
}

func newRemoteFixture(t *testing.T) *remoteFixture {
	t.Helper()
	f := newFixture(t)

	remoteHome := filepath.Join(f.root, "remote-home")
	remoteBinDir := filepath.Join(f.root, "remote-bin")
	workRepo := filepath.Join(f.home, "work")
	for _, dir := range []string{remoteHome, remoteBinDir, workRepo} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	initGitRepo(t, workRepo)
	installStageSkills(t, remoteHome)

	writeExe(t, filepath.Join(remoteBinDir, "mise"), `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/mise.log"
if [ -f "$FIXTURE_DIR/mise-fail" ]; then
    exit 1
fi
`)
	installRemoteRecadoStub(t, remoteBinDir)

	f.setEnv("SSH_STUB_HOME", remoteHome)
	f.setEnv("SSH_STUB_REMOTE_BIN", remoteBinDir)
	f.writeMachinesTOML(`
[self]
id = "testinstallationid"

[machines.rpi]
kind = "ssh"
target = "pi-ssh"
`)
	holdRelayInstanceLock(t, f, "rpi")

	return &remoteFixture{
		fixture:      f,
		remoteHome:   remoteHome,
		remoteBinDir: remoteBinDir,
		workRepo:     workRepo,
	}
}

func (rf *remoteFixture) remoteWorktree(subagentName string) string {
	return filepath.Join(rf.remoteHome, "personal", filepath.Base(rf.workRepo)+"-"+subagentName)
}

const remoteSubagentNameShell = `name=$(printf '%s\n' "$*" | sed -n 's/.*\(subagent-build-[a-z0-9][a-z0-9]*\).*/\1/p')`

func wrapSSH(t *testing.T, rf *remoteFixture, body string) {
	t.Helper()
	path := filepath.Join(rf.binDir, "ssh")
	orig := path + ".orig"
	if err := os.Rename(path, orig); err != nil {
		t.Fatalf("rename ssh stub: %v", err)
	}
	writeExe(t, path, "#!/bin/sh\nset -eu\n"+body+"\nexec \""+orig+"\" \"$@\"\n")
}

func (rf *remoteFixture) startLaunchProcess(t *testing.T, stdin string) (*exec.Cmd, <-chan runResult) {
	t.Helper()
	done := make(chan runResult, 1)
	cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	cmd.Stdin = strings.NewReader(stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start launch: %v", err)
	}
	go func() {
		err := cmd.Wait()
		code := 0
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		done <- runResult{stdout: outBuf.String(), stderr: errBuf.String(), code: code}
	}()
	return cmd, done
}

func (rf *remoteFixture) startLaunch(t *testing.T, stdin string) <-chan runResult {
	t.Helper()
	_, done := rf.startLaunchProcess(t, stdin)
	return done
}

// killLaunchDuringInit starts a launch whose remote git init blocks just after
// entering, then kills the launch process group so it leaves the same state as
// a launch interrupted during initialization. It restores the remote git stub.
func (rf *remoteFixture) killLaunchDuringInit(t *testing.T) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	started := filepath.Join(rf.root, "init-started")
	gate := filepath.Join(rf.root, "init-gate")
	releaseGate := newFIFOGate(t, gate)
	t.Cleanup(releaseGate)
	sshPIDFile := filepath.Join(rf.root, "init-ssh.pid")
	sshPath := filepath.Join(rf.binDir, "ssh")
	sshOrig := sshPath + ".kill-orig"
	if err := os.Rename(sshPath, sshOrig); err != nil {
		t.Fatalf("rename ssh stub: %v", err)
	}
	writeExe(t, sshPath, fmt.Sprintf("#!/bin/sh\nset -eu\nprintf '%%s\\n' $$ > %q\nexec %q \"$@\"\n", sshPIDFile, sshOrig))
	defer func() {
		_ = os.Remove(sshPath)
		_ = os.Rename(sshOrig, sshPath)
	}()
	gitPath := filepath.Join(rf.remoteBinDir, "git")
	writeExe(t, gitPath, fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1:-}" = "init" ]; then
    : > %q
    read _ < %q || true
fi
exec %q "$@"
`, started, gate, realGit))
	defer func() { _ = os.Remove(gitPath) }()

	cmd, done := rf.startLaunchProcess(t, "Killed launch.\n")
	waitForFile(t, started)
	sshPID, err := strconv.Atoi(strings.TrimSpace(readFileString(t, sshPIDFile)))
	if err != nil {
		t.Fatalf("parse ssh pid: %v", err)
	}
	for _, pid := range []int{cmd.Process.Pid, sshPID} {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			t.Fatalf("kill process group %d: %v", pid, err)
		}
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("killed launch did not exit")
	}
}

func assertNoInitMarkers(t *testing.T, root string) {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(d.Name(), ".recado-init") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(found) > 0 {
		t.Fatalf("init markers created: %v", found)
	}
}

func (rf *remoteFixture) assertNoBranchesOrWorktrees(t *testing.T) {
	t.Helper()
	personalDir := filepath.Join(rf.remoteHome, "personal")
	if entries, err := os.ReadDir(personalDir); err == nil && len(entries) > 0 {
		t.Fatalf("expected no remote worktrees in %s, found: %v", personalDir, entries)
	}
	remoteRepo := filepath.Join(rf.remoteHome, "work")
	if _, err := os.Stat(filepath.Join(remoteRepo, ".git")); err == nil {
		refs := gitOutput(t, remoteRepo, "for-each-ref", "--format=%(refname:short)", "refs/heads")
		if refs != "" {
			t.Fatalf("expected no remote branches in %s, found:\n%s", remoteRepo, refs)
		}
	}
}

func (rf *remoteFixture) assertNoPromptFiles(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(rf.tmpDir)
	if err != nil {
		t.Fatalf("readdir tmpdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "subagent-prompt.") {
			t.Fatalf("expected no leftover prompt file in %s, found %s", rf.tmpDir, e.Name())
		}
	}
}

func rewriteMachinesAtPromptRead(t *testing.T, rf *remoteFixture, content string) {
	t.Helper()
	replacement := filepath.Join(rf.root, "machines-mid-launch.toml")
	if err := os.WriteFile(replacement, []byte(content), 0o644); err != nil {
		t.Fatalf("write replacement machines.toml: %v", err)
	}
	target := filepath.Join(rf.home, ".config", "recado", "machines.toml")
	wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *'[ ! -e "$1" ]'*)
    cp %q %q
    ;;
esac`, replacement, target))
}

func TestRemoteLaunchLocalChecksBeforeHost(t *testing.T) {
	t.Parallel()

	t.Run("unknown host refuses before any ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "nope", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "unknown host: nope")
		if rf.readLog("ssh.log") != "" {
			t.Fatalf("unknown host ran ssh:\n%s", rf.readLog("ssh.log"))
		}
		if rf.readLog("rex.log") != "" {
			t.Fatalf("unknown host ran rex:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("non-ssh host refuses before any ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeMachinesTOML(`
[machines.box]
kind = "docker"
target = "box"
`)
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "box", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "not an ssh machine")
		assertContains(t, stderr, "(kind: docker)")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("machines.toml the core refuses fails with its file and line", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeMachinesTOML(`
[machines.rpi]
kind = "ssh"
target = "-oProxyCommand=evil"
`)
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "machines.toml:4:")
		assertContains(t, stderr, "invalid machine target")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("ignores keys in non-machines section after target host", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeMachinesTOML(`
[machines.rpi]
kind = "ssh"
target = "pi-ssh"

[other]
kind = "local"
target = "wrong"
`)
		_, stderr, code := rf.runInDir(rf.workRepo, "Build with other section.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, rf.readLog("ssh.log"), "pi-ssh")
		assertNotContains(t, rf.readLog("ssh.log"), "wrong")
	})

	t.Run("cwd outside git repo fails before ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		nonGit := filepath.Join(rf.home, "plain")
		if err := os.MkdirAll(nonGit, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", nonGit)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "needs --cwd in a git repository")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("cwd with unborn HEAD fails before ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		emptyRepo := filepath.Join(rf.home, "empty-repo")
		if err := os.MkdirAll(emptyRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		gitOutput(t, emptyRepo, "init", "-q")
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", emptyRepo)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "has no commit to push")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("repo at HOME fails before ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		gitOutput(t, rf.home, "init", "-q")
		gitOutput(t, rf.home, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "home")
		_, stderr, code := rf.runInDir(rf.home, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", rf.home)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "repo is HOME")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("repo outside HOME fails before ssh or rex", func(t *testing.T) {
		rf := newRemoteFixture(t)
		_, stderr, code := rf.runInDir(rf.repoDir, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", rf.repoDir)
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "is not under")
		if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
			t.Fatalf("expected no ssh/rex calls")
		}
	})

	t.Run("local preflight and recado checks fail before any ssh", func(t *testing.T) {
		t.Run("agy preflight exhausted", func(t *testing.T) {
			rf := newRemoteFixture(t)
			p := rf.stageProfile("refine")
			if p.Harness != "agy" {
				t.Skipf("refine profile now uses %s, not agy; preflight scenario does not apply", p.Harness)
			}
			if p.Fallback != nil {
				t.Skipf("refine profile now has a fallback; preflight failure scenario does not apply")
			}
			switch strings.ToLower(strings.SplitN(p.Model, "-", 2)[0]) {
			case "gemini":
				rf.writeFixtureFile("agy-usage", "Gemini Models\tWeekly Limit Remaining\t0%\t1970-01-01T00:00:00Z\n")
			case "claude":
				rf.writeFixtureFile("agy-usage", "Claude and GPT models\tWeekly Limit Remaining\t0%\t1970-01-01T00:00:00Z\n")
			default:
				rf.writeFixtureFile("agy-usage-fail", "1")
			}
			_, stderr, code := rf.runInDir(rf.workRepo, "Refine remotely.\n",
				"launch", "--host", "rpi", "--stage", "refine", "--item", "widget")
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, "harness preflight failed")
			if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
				t.Fatalf("expected no ssh/rex calls on preflight failure")
			}
		})

		t.Run("recado whoami fails", func(t *testing.T) {
			rf := newRemoteFixture(t)
			rf.unsetEnv("RECADO_ADDR")
			_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
				"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, "recado whoami")
			if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
				t.Fatalf("expected no ssh/rex calls on recado whoami failure")
			}
		})

		t.Run("recado whoami unusable address", func(t *testing.T) {
			rf := newRemoteFixture(t)
			rf.setEnv("RECADO_ADDR", "other/manager")
			_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
				"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, "unusable address")
			if rf.readLog("ssh.log") != "" || rf.readLog("rex.log") != "" {
				t.Fatalf("expected no ssh/rex calls on bad recado address")
			}
		})
	})

	t.Run("missing REX_BLOCK still succeeds for remote launch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.unsetEnv("REX_BLOCK")
		stdout, stderr, code := rf.runInDir(rf.workRepo, "Build without REX_BLOCK.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		if resp.Window != "win-1" {
			t.Errorf("window = %q, want win-1", resp.Window)
		}
	})
}

func TestRemoteLaunchInitPushWorktreePromptAndRecord(t *testing.T) {
	rf := newRemoteFixture(t)
	// Remove local skills so we prove skills resolve on the Host, not locally.
	if err := os.RemoveAll(filepath.Join(rf.home, ".agents", "skills")); err != nil {
		t.Fatalf("remove local skills: %v", err)
	}

	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the remote widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}

	resp := parseLaunchJSON(t, stdout)
	if !strings.HasPrefix(resp.Name, "subagent-build-") {
		t.Errorf("name = %q, want prefix subagent-build-", resp.Name)
	}
	wantLocalReport := filepath.Join(rf.workRepo, ".agents", "reports", "widget-build.md")
	if resp.Report != wantLocalReport {
		t.Errorf("report = %q, want local %q", resp.Report, wantLocalReport)
	}

	wantRemoteWT := rf.remoteWorktree(resp.Name)
	if _, err := os.Stat(wantRemoteWT); err != nil {
		t.Fatalf("remote worktree missing at %s: %v", wantRemoteWT, err)
	}
	remoteRepo := filepath.Join(rf.remoteHome, "work")
	localHead := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
	remoteHead := gitOutput(t, wantRemoteWT, "rev-parse", "HEAD")
	if remoteHead != localHead {
		t.Errorf("remote worktree HEAD = %s, want %s", remoteHead, localHead)
	}
	branchHead := gitOutput(t, remoteRepo, "rev-parse", "refs/heads/"+resp.Name)
	if branchHead != localHead {
		t.Errorf("remote branch %s = %s, want %s", resp.Name, branchHead, localHead)
	}

	sshLog := rf.readLog("ssh.log")
	assertContains(t, sshLog, "git init")
	assertContains(t, sshLog, "git-receive-pack")
	assertContains(t, sshLog, "worktree add")
	assertContains(t, sshLog, "mise trust")
	assertContains(t, rf.readLog("mise.log"), "trust")
	assertNoInitMarkers(t, rf.remoteHome)
	assertReturnRouteEnrolled(t, rf, "manager")
	assertNotContains(t, rf.readLog("recado.log"), "Return route open")

	// The fixture's installation id, which is not this machine's hostname.
	wantUpstream := "recado+upstream://testinstallationid/manager"
	wantRemoteReport := filepath.Join(remoteRepo, ".agents", "reports", "widget-build.md")

	prompt := rf.readLog("prompt.md")
	assertContains(t, prompt, filepath.Join(rf.remoteHome, ".agents", "skills", "tdd", "SKILL.md"))
	assertContains(t, prompt, wantUpstream)
	assertContains(t, prompt, "Write your full report to "+wantRemoteReport+";")
	assertContains(t, prompt, "--meta report="+wantLocalReport)
	assertNotContains(t, prompt, "Write your full report to "+wantLocalReport)

	buildProfile := rf.stageProfile("build")
	harnessEnv := rf.readLog(buildProfile.Harness + "-env")
	assertContains(t, harnessEnv, "RECADO_ADDR="+resp.Name)
	assertContains(t, harnessEnv, "RECADO_MANAGER="+wantUpstream)
	assertStageProfileLog(t, rf.fixture, buildProfile.modelProfile, buildProfile.Model, buildProfile.Effort)

	rexLog := rf.readLog("rex.log")
	assertContains(t, rexLog, "rpi ls --json")
	assertContains(t, rexLog, "rpi new subagents -c "+rf.remoteHome+" --json")
	assertContains(t, rexLog, "rpi window new -s session:remote-subagents "+resp.Name+" -c "+wantRemoteWT)

	rec := rf.onlyRecord()
	if rec.Host != "rpi" || rec.CWD != wantRemoteWT || rec.Report != wantLocalReport ||
		rec.RemoteReport != wantRemoteReport || rec.Main != rf.workRepo || rec.Caller != wantUpstream || !rec.BriefRead {
		t.Fatalf("unexpected state record: %+v", rec)
	}
}

func TestRemoteLaunchAgyTrustsRemoteWorktreeAndPushesWorktreeHead(t *testing.T) {
	rf := newRemoteFixture(t)

	localWT := filepath.Join(rf.home, "wt-branch")
	createWorktree(t, rf.workRepo, localWT, "wt-branch")
	gitOutput(t, localWT, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "wt-specific-commit")
	wantHead := gitOutput(t, localWT, "rev-parse", "HEAD")

	stdout, stderr, code := rf.runInDir(localWT, "Refine remotely with agy.\n",
		"launch", "--host", "rpi", "--stage", "refine", "--item", "agy-wt", "--cwd", localWT, "--harness", "agy")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)
	wantRemoteWT := rf.remoteWorktree(resp.Name)

	assertContains(t, rf.readLog("agy.log"), fmt.Sprintf(`--settings={"trustedWorkspaces":[%q]}`, wantRemoteWT))

	gotHead := gitOutput(t, wantRemoteWT, "rev-parse", "HEAD")
	if gotHead != wantHead {
		t.Errorf("remote wt HEAD = %s, want worktree HEAD %s", gotHead, wantHead)
	}
}

func TestRemoteLaunchExistingRepoMultipleStagesAndReportNumbering(t *testing.T) {
	t.Parallel()

	t.Run("pushes new local commit into existing remote repo", func(t *testing.T) {
		rf := newRemoteFixture(t)
		_, stderr, code := rf.runInDir(rf.workRepo, "First launch.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("first launch exit = %d, stderr:\n%s", code, stderr)
		}

		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "second")
		secondHead := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")

		stdout, stderr, code := rf.runInDir(rf.workRepo, "Second launch.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "gadget")
		if code != 0 {
			t.Fatalf("second launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		remoteHead := gitOutput(t, rf.remoteWorktree(resp.Name), "rev-parse", "HEAD")
		if remoteHead != secondHead {
			t.Errorf("second remote wt HEAD = %s, want %s", remoteHead, secondHead)
		}
	})

	t.Run("two stages of one item on one host and remote report numbering", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir remote repo: %v", err)
		}
		gitOutput(t, remoteRepo, "init", "-q")
		gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/base")
		// Pre-create an existing remote report for build to verify disk-based -r2 numbering too.
		remoteReportsDir := filepath.Join(remoteRepo, ".agents", "reports")
		if err := os.MkdirAll(remoteReportsDir, 0o755); err != nil {
			t.Fatalf("mkdir remote reports: %v", err)
		}
		if err := os.WriteFile(filepath.Join(remoteReportsDir, "widget-build.md"), []byte("prior\n"), 0o644); err != nil {
			t.Fatalf("seed remote report: %v", err)
		}

		out1, err1, code1 := rf.runInDir(rf.workRepo, "Build 1.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code1 != 0 {
			t.Fatalf("build 1 exit = %d, stderr:\n%s", code1, err1)
		}
		resp1 := parseLaunchJSON(t, out1)

		out2, err2, code2 := rf.runInDir(rf.workRepo, "Build 2.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code2 != 0 {
			t.Fatalf("build 2 exit = %d, stderr:\n%s", code2, err2)
		}
		resp2 := parseLaunchJSON(t, out2)

		out3, err3, code3 := rf.runInDir(rf.workRepo, "Refine.\n",
			"launch", "--host", "rpi", "--stage", "refine", "--item", "widget")
		if code3 != 0 {
			t.Fatalf("refine exit = %d, stderr:\n%s", code3, err3)
		}
		resp3 := parseLaunchJSON(t, out3)

		if resp1.Name == resp2.Name || resp2.Name == resp3.Name {
			t.Fatalf("expected distinct subagent names, got %q, %q, %q", resp1.Name, resp2.Name, resp3.Name)
		}
		for _, r := range []launchResponse{resp1, resp2, resp3} {
			if _, err := os.Stat(rf.remoteWorktree(r.Name)); err != nil {
				t.Fatalf("missing remote worktree for %s: %v", r.Name, err)
			}
		}

		recs := rf.readRecords()
		if recs[resp1.Window].RemoteReport != filepath.Join(remoteReportsDir, "widget-build-r2.md") {
			t.Errorf("build 1 remote_report = %q, want widget-build-r2.md", recs[resp1.Window].RemoteReport)
		}
		if recs[resp2.Window].RemoteReport != filepath.Join(remoteReportsDir, "widget-build-r3.md") {
			t.Errorf("build 2 remote_report = %q, want widget-build-r3.md", recs[resp2.Window].RemoteReport)
		}
		if recs[resp3.Window].RemoteReport != filepath.Join(remoteReportsDir, "widget-refine.md") {
			t.Errorf("refine remote_report = %q, want widget-refine.md", recs[resp3.Window].RemoteReport)
		}
		// Second launch should reuse existing remote subagents session without creating another.
		if strings.Count(rf.readLog("rex.log"), "rpi new subagents") != 1 {
			t.Errorf("expected exactly 1 'rex new subagents', got:\n%s", rf.readLog("rex.log"))
		}
	})
}

func TestRemoteLaunchRefusalsNeverOverwriteOrPush(t *testing.T) {
	t.Parallel()

	t.Run("non-git remote directory", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		sentinel := filepath.Join(remoteRepo, "sentinel")
		if err := os.WriteFile(sentinel, []byte("keep me\n"), 0o644); err != nil {
			t.Fatalf("write sentinel: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "not a git repo")
		assertContains(t, stderr, "refusing to overwrite")
		got, _ := os.ReadFile(sentinel)
		if string(got) != "keep me\n" {
			t.Fatalf("sentinel was overwritten: %q", got)
		}
		assertNotContains(t, rf.readLog("ssh.log"), "git init")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("non-git remote directory inside a parent git repository", func(t *testing.T) {
		rf := newRemoteFixture(t)
		gitOutput(t, rf.remoteHome, "init", "-q")
		gitOutput(t, rf.workRepo, "push", "-q", rf.remoteHome, "HEAD:refs/heads/base")
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		sentinel := filepath.Join(remoteRepo, "sentinel")
		if err := os.WriteFile(sentinel, []byte("keep me\n"), 0o644); err != nil {
			t.Fatalf("write sentinel: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "not a git repo")
		assertContains(t, stderr, "refusing to overwrite")
		got, _ := os.ReadFile(sentinel)
		if string(got) != "keep me\n" {
			t.Fatalf("sentinel was overwritten: %q", got)
		}
		assertNotContains(t, rf.readLog("ssh.log"), "git init")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("broken symlink at remote repo path", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.Symlink("/nonexistent-target", remoteRepo); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "not a git repo")
		assertContains(t, stderr, "refusing to overwrite")
		target, err := os.Readlink(remoteRepo)
		if err != nil || target != "/nonexistent-target" {
			t.Fatalf("broken symlink was replaced: %q (%v)", target, err)
		}
		assertNotContains(t, rf.readLog("ssh.log"), "git init")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("regular file at remote repo path", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.WriteFile(remoteRepo, []byte("keep me\n"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "not a git repo")
		assertContains(t, stderr, "refusing to overwrite")
		got, _ := os.ReadFile(remoteRepo)
		if string(got) != "keep me\n" {
			t.Fatalf("remote file was overwritten: %q", got)
		}
		assertNotContains(t, rf.readLog("ssh.log"), "git init")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("remote repo lacks base commit and names all roots", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		gitOutput(t, remoteRepo, "init", "-q")
		gitOutput(t, remoteRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "unrelated")

		firstRoot := gitOutput(t, rf.workRepo, "rev-list", "--max-parents=0", "HEAD")
		firstBranch := gitOutput(t, rf.workRepo, "symbolic-ref", "--short", "HEAD")

		gitOutput(t, rf.workRepo, "checkout", "-q", "--orphan", "newer-root")
		gitOutputWithEnv(t, rf.workRepo, []string{"GIT_COMMITTER_DATE=2030-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2030-01-01T00:00:00Z"}, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "newer-root")
		secondRoot := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "merge", "-q", "--allow-unrelated-histories", "--no-edit", firstBranch)

		_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "lacks base commit")
		assertContains(t, stderr, firstRoot)
		assertContains(t, stderr, secondRoot)
		assertContains(t, stderr, "refusing to overwrite")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("accepts multi-root repo sharing older root", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		gitOutput(t, remoteRepo, "init", "-q")
		firstBranch := gitOutput(t, rf.workRepo, "symbolic-ref", "--short", "HEAD")
		gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/older")
		gitOutput(t, rf.workRepo, "checkout", "-q", "--orphan", "newer-root")
		gitOutputWithEnv(t, rf.workRepo, []string{"GIT_COMMITTER_DATE=2030-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2030-01-01T00:00:00Z"}, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "newer-root")
		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "merge", "-q", "--allow-unrelated-histories", "--no-edit", firstBranch)

		_, stderr, code := rf.runInDir(rf.workRepo, "Multi-root.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, rf.readLog("ssh.log"), "git-receive-pack")
	})

	t.Run("never overwrites existing remote worktree path", func(t *testing.T) {
		rf := newRemoteFixture(t)
		// Wrap ssh so the first remote check sees the exact worktree path it asked about,
		// created with a sentinel file for the Subagent's generated name.
		wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *wt-exists*)
    %s
    wt=%q/personal/work-"$name"
    mkdir -p "$wt"
    printf 'keep me\n' > "$wt/sentinel"
    ;;
esac`, remoteSubagentNameShell, rf.remoteHome))

		_, stderr, code := rf.runInDir(rf.workRepo, "Existing wt.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "already exists")
		assertContains(t, stderr, "refusing to overwrite")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
		matches, _ := filepath.Glob(filepath.Join(rf.remoteHome, "personal", "work-subagent-build-*", "sentinel"))
		if len(matches) != 1 {
			t.Fatalf("expected sentinel preserved, matches: %v", matches)
		}
		got, _ := os.ReadFile(matches[0])
		if string(got) != "keep me\n" {
			t.Fatalf("sentinel modified: %q", got)
		}
	})

	t.Run("refuses existing remote branch and leaves it intact", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir remote repo: %v", err)
		}
		gitOutput(t, remoteRepo, "init", "-q")
		gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/base")
		// Advance local HEAD so we can distinguish the existing remote branch commit from local HEAD.
		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "newer-local")
		sentinelCommit := gitOutput(t, remoteRepo, "rev-parse", "refs/heads/base")

		nameFile := filepath.Join(rf.root, "subagent.name")
		wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *branch-exists*)
    %s
    git -C %q branch "$name" %q
    printf '%%s\n' "$name" > %q
    ;;
esac`, remoteSubagentNameShell, remoteRepo, sentinelCommit, nameFile))

		_, stderr, code := rf.runInDir(rf.workRepo, "Existing branch.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "remote branch already exists on rpi")
		assertContains(t, stderr, "refusing to overwrite")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}

		branch := strings.TrimSpace(readFileString(t, nameFile))
		gotCommit := gitOutput(t, remoteRepo, "rev-parse", "refs/heads/"+branch)
		if gotCommit != sentinelCommit {
			t.Fatalf("existing branch %s modified: got %s, want %s", branch, gotCommit, sentinelCommit)
		}
	})
}

func TestRemoteLaunchAcceptsBareRemoteRepo(t *testing.T) {
	rf := newRemoteFixture(t)
	remoteRepo := filepath.Join(rf.remoteHome, "work")
	gitOutput(t, rf.remoteHome, "init", "-q", "--bare", remoteRepo)
	gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/base")

	_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	assertContains(t, rf.readLog("ssh.log"), "git-receive-pack")
	assertNoInitMarkers(t, rf.remoteHome)
}

func TestRemoteLaunchConcurrentRepoInitBothSucceed(t *testing.T) {
	rf := newRemoteFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	writeExe(t, filepath.Join(rf.remoteBinDir, "git"), fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1:-}" = "init" ]; then
    printf x >> "$FIXTURE_DIR/init-entered"
    n=0
    while [ "$(wc -c < "$FIXTURE_DIR/init-entered")" -lt 2 ] && [ "$n" -lt 200 ]; do
        sleep 0.01
        n=$((n + 1))
    done
    if ! mkdir "$FIXTURE_DIR/init-winner" 2>/dev/null && mkdir "$FIXTURE_DIR/init-failed-once" 2>/dev/null; then
        printf 'fatal: cannot copy template: File exists\n' >&2
        exit 128
    fi
fi
exec %q "$@"
`, realGit))

	runs := []<-chan runResult{
		rf.startLaunch(t, "First launch.\n"),
		rf.startLaunch(t, "Second launch.\n"),
	}
	for i, ch := range runs {
		res := <-ch
		if res.code != 0 {
			t.Errorf("launch %d exit = %d, stderr:\n%s", i+1, res.code, res.stderr)
		}
	}

	remoteRepo := filepath.Join(rf.remoteHome, "work")
	if got := gitOutput(t, remoteRepo, "rev-parse", "--git-dir"); got == "" {
		t.Fatal("remote repo is not a git repository")
	}
}

// The repository path can sit inside a parent git repository, for example a
// dotfiles home. The init check must see the path itself, not the parent.
func TestRemoteLaunchConcurrentFirstLaunchInsideParentGitRepo(t *testing.T) {
	rf := newRemoteFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	gitOutput(t, rf.remoteHome, "init", "-q")
	gate := filepath.Join(rf.root, "init-gate")
	releaseGate := newFIFOGate(t, gate)
	writeExe(t, filepath.Join(rf.remoteBinDir, "git"), fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1:-}" = "init" ] && mkdir "$FIXTURE_DIR/init-claimed" 2>/dev/null; then
    : > "$FIXTURE_DIR/init-waiting"
    read _ < %q || true
fi
exec %q "$@"
`, gate, realGit))

	first := rf.startLaunch(t, "First launch.\n")
	waitForFile(t, filepath.Join(rf.root, "init-waiting"))
	second := rf.startLaunch(t, "Second launch.\n")
	var secondRes runResult
	select {
	case secondRes = <-second:
	case <-time.After(30 * time.Second):
		releaseGate()
		t.Fatal("second launch did not finish")
	}
	releaseGate()
	var firstRes runResult
	select {
	case firstRes = <-first:
	case <-time.After(30 * time.Second):
		t.Fatal("first launch did not finish")
	}
	if secondRes.code != 0 {
		t.Errorf("second launch exit = %d, stderr:\n%s", secondRes.code, secondRes.stderr)
	}
	if firstRes.code != 0 {
		t.Errorf("first launch exit = %d, stderr:\n%s", firstRes.code, firstRes.stderr)
	}
}

// A concurrent launch can inspect the directory while another's git init has
// created it but has not finished; it must not refuse it as a non-git path.
func TestRemoteLaunchConcurrentInspectDuringInitDoesNotRefuse(t *testing.T) {
	rf := newRemoteFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	gate := filepath.Join(rf.root, "init-gate")
	releaseGate := newFIFOGate(t, gate)
	writeExe(t, filepath.Join(rf.remoteBinDir, "git"), fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1:-}" = "init" ] && mkdir "$FIXTURE_DIR/init-entered" 2>/dev/null; then
    mkdir -p "$3/.git/hooks" "$3/.git/objects" "$3/.git/refs/heads"
    printf '[core]\n' > "$3/.git/config"
    : > "$FIXTURE_DIR/partial-ready"
    read _ < %q || true
fi
exec %q "$@"
`, gate, realGit))

	first := rf.startLaunch(t, "First.\n")
	waitForFile(t, filepath.Join(rf.root, "partial-ready"))
	second := rf.startLaunch(t, "Second.\n")
	var secondRes runResult
	select {
	case secondRes = <-second:
	case <-time.After(30 * time.Second):
		releaseGate()
		t.Fatal("second launch did not finish")
	}
	releaseGate()
	var firstRes runResult
	select {
	case firstRes = <-first:
	case <-time.After(30 * time.Second):
		t.Fatal("first launch did not finish")
	}
	if secondRes.code != 0 {
		t.Errorf("second launch exit = %d, stderr:\n%s", secondRes.code, secondRes.stderr)
	}
	if firstRes.code != 0 {
		t.Errorf("first launch exit = %d, stderr:\n%s", firstRes.code, firstRes.stderr)
	}
	assertNoInitMarkers(t, rf.remoteHome)
}

// A failed git init must leave no directory and show git's own error, and a
// later launch must be able to initialize the path.
func TestRemoteLaunchFailedInitLeavesNoRepoForRetry(t *testing.T) {
	rf := newRemoteFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	gitPath := filepath.Join(rf.remoteBinDir, "git")
	writeExe(t, gitPath, fmt.Sprintf(`#!/bin/sh
if [ "${1:-}" = "init" ]; then
    printf 'xcrun: error: invalid active developer path\n' >&2
    exit 1
fi
exec %q "$@"
`, realGit))

	remoteRepo := filepath.Join(rf.remoteHome, "work")
	_, stderr, code := rf.runInDir(rf.workRepo, "First.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code == 0 {
		t.Fatal("launch with failing git init succeeded")
	}
	assertContains(t, stderr, "cannot initialize remote repo on rpi")
	assertContains(t, stderr, "xcrun: error: invalid active developer path")
	if _, err := os.Stat(remoteRepo); !os.IsNotExist(err) {
		t.Fatalf("failed init left %s: %v", remoteRepo, err)
	}
	assertNoInitMarkers(t, rf.remoteHome)

	writeExe(t, gitPath, fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", realGit))
	_, stderr, code = rf.runInDir(rf.workRepo, "Retry.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch retry exit = %d, stderr:\n%s", code, stderr)
	}
	assertNoInitMarkers(t, rf.remoteHome)
}

// A killed or interrupted git init can leave an empty directory or a partial
// .git; a later launch must recover both without a marker file.
func TestRemoteLaunchRecoversKilledInitLeftover(t *testing.T) {
	t.Run("empty leftover directory", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Retry.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := gitOutput(t, remoteRepo, "rev-parse", "--git-dir"); got == "" {
			t.Fatal("remote repo was not initialized")
		}
		assertNoInitMarkers(t, rf.remoteHome)
	})

	t.Run("half-made .git", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(filepath.Join(remoteRepo, ".git", "hooks"), 0o755); err != nil {
			t.Fatalf("mkdir partial .git: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(remoteRepo, ".git", "objects"), 0o755); err != nil {
			t.Fatalf("mkdir partial objects: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(remoteRepo, ".git", "refs", "heads"), 0o755); err != nil {
			t.Fatalf("mkdir partial refs: %v", err)
		}
		if err := os.WriteFile(filepath.Join(remoteRepo, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
			t.Fatalf("write partial config: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Retry.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		if got := gitOutput(t, remoteRepo, "rev-parse", "--git-dir"); got == "" {
			t.Fatal("remote repo was not initialized")
		}
		assertNoInitMarkers(t, rf.remoteHome)
	})
}

// A killed launch must not leave permission to overwrite a directory the owner
// later puts at the path.
func TestRemoteLaunchRefusesOwnerDirectoryAfterKilledInit(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.killLaunchDuringInit(t)
	remoteRepo := filepath.Join(rf.remoteHome, "work")
	if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sentinel := filepath.Join(remoteRepo, "notes.txt")
	if err := os.WriteFile(sentinel, []byte("keep me\n"), 0o644); err != nil {
		t.Fatalf("write owner file: %v", err)
	}
	before := rf.readLog("ssh.log")
	_, stderr, code := rf.runInDir(rf.workRepo, "Do work.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code == 0 {
		t.Fatalf("expected non-zero exit, stderr:\n%s", stderr)
	}
	assertContains(t, stderr, "not a git repo")
	assertContains(t, stderr, "refusing to overwrite")
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "keep me\n" {
		t.Fatalf("owner file changed: %q (%v)", got, err)
	}
	entries, err := os.ReadDir(remoteRepo)
	if err != nil {
		t.Fatalf("read owner dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "notes.txt" {
		t.Fatalf("owner directory changed: %v", entries)
	}
	appended := strings.TrimPrefix(rf.readLog("ssh.log"), before)
	assertNotContains(t, appended, "git init")
	assertNotContains(t, appended, "git-receive-pack")
	if rf.readLog("rex.log") != "" {
		t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
	}
	assertNoInitMarkers(t, rf.remoteHome)
}

// A killed launch must not leave permission to overwrite a branch the owner
// later has in a repository at the path.
func TestRemoteLaunchRefusesExistingBranchAfterKilledInit(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.killLaunchDuringInit(t)
	remoteRepo := filepath.Join(rf.remoteHome, "work")
	if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
		t.Fatalf("mkdir remote repo: %v", err)
	}
	gitOutput(t, remoteRepo, "init", "-q")
	gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/base")
	gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "newer-local")
	sentinelCommit := gitOutput(t, remoteRepo, "rev-parse", "refs/heads/base")

	nameFile := filepath.Join(rf.root, "subagent.name")
	wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *branch-exists*)
    %s
    git -C %q branch "$name" %q
    printf '%%s\n' "$name" > %q
    ;;
esac`, remoteSubagentNameShell, remoteRepo, sentinelCommit, nameFile))

	before := rf.readLog("ssh.log")
	_, stderr, code := rf.runInDir(rf.workRepo, "Existing branch.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code == 0 {
		t.Fatalf("expected non-zero exit")
	}
	assertContains(t, stderr, "remote branch already exists on rpi")
	assertContains(t, stderr, "refusing to overwrite")
	branch := strings.TrimSpace(readFileString(t, nameFile))
	gotCommit := gitOutput(t, remoteRepo, "rev-parse", "refs/heads/"+branch)
	if gotCommit != sentinelCommit {
		t.Fatalf("existing branch %s modified: got %s, want %s", branch, gotCommit, sentinelCommit)
	}
	appended := strings.TrimPrefix(rf.readLog("ssh.log"), before)
	assertNotContains(t, appended, "git-receive-pack")
	if rf.readLog("rex.log") != "" {
		t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
	}
	assertNoInitMarkers(t, rf.remoteHome)
}

// A launch that inspects after another first launch initialized the repository
// but before its push sees an empty repository, which has no refs to overwrite.
func TestRemoteLaunchInspectBetweenInitAndPushSeesEmptyRepoReady(t *testing.T) {
	rf := newRemoteFixture(t)
	pushEntered := filepath.Join(rf.root, "push-entered")
	releasePush := filepath.Join(rf.root, "push-release")
	wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *git-receive-pack*)
    printf x >> %q
    n=0
    while [ ! -e %q ] && [ "$n" -lt 3000 ]; do
        sleep 0.01
        n=$((n + 1))
    done
    ;;
esac`, pushEntered, releasePush))

	first := rf.startLaunch(t, "First.\n")
	waitForCondition(t, "first push to start", func() bool {
		b, err := os.ReadFile(pushEntered)
		return err == nil && len(b) >= 1
	})
	second := rf.startLaunch(t, "Second.\n")
	released := false
	release := func() {
		if !released {
			released = true
			_ = os.WriteFile(releasePush, []byte("1"), 0o644)
		}
	}
	defer release()
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case res := <-second:
			release()
			<-first
			t.Fatalf("second launch exit = %d, stderr:\n%s", res.code, res.stderr)
		default:
		}
		if b, err := os.ReadFile(pushEntered); err == nil && len(b) >= 2 {
			release()
			break
		}
		if time.Now().After(deadline) {
			release()
			t.Fatal("second launch did not reach push")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitRes := func(ch <-chan runResult, what string) runResult {
		select {
		case res := <-ch:
			return res
		case <-time.After(30 * time.Second):
			t.Fatalf("%s launch did not finish", what)
			return runResult{}
		}
	}
	secondRes := waitRes(second, "second")
	firstRes := waitRes(first, "first")
	if secondRes.code != 0 {
		t.Errorf("second launch exit = %d, stderr:\n%s", secondRes.code, secondRes.stderr)
	}
	if firstRes.code != 0 {
		t.Errorf("first launch exit = %d, stderr:\n%s", firstRes.code, firstRes.stderr)
	}
}

func TestRemoteLaunchMiseSetupAndRollback(t *testing.T) {
	t.Parallel()

	t.Run("succeeds when mise is not installed on host", func(t *testing.T) {
		rf := newRemoteFixture(t)
		if err := os.Remove(filepath.Join(rf.remoteBinDir, "mise")); err != nil {
			t.Fatalf("remove mise stub: %v", err)
		}
		// Build a clean system bin dir containing standard tools (sh, git, cksum, etc.) without mise.
		sysBin := filepath.Join(rf.root, "sysbin")
		if err := os.MkdirAll(sysBin, 0o755); err != nil {
			t.Fatalf("mkdir sysbin: %v", err)
		}
		for _, tool := range []string{"git", "cksum"} {
			toolPath, err := exec.LookPath(tool)
			if err != nil {
				t.Fatalf("lookpath %s: %v", tool, err)
			}
			if err := os.Symlink(toolPath, filepath.Join(sysBin, tool)); err != nil {
				t.Fatalf("symlink %s: %v", tool, err)
			}
		}
		rf.setEnv("PATH", rf.binDir+":"+sysBin+":/usr/bin:/bin")

		_, stderr, code := rf.runInDir(rf.workRepo, "No mise.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch without mise exit = %d, stderr:\n%s", code, stderr)
		}
		if rf.readLog("mise.log") != "" {
			t.Fatalf("mise should not have been called: %s", rf.readLog("mise.log"))
		}
	})

	t.Run("mise trust failure cleans up worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("mise-fail", "1")
		_, stderr, code := rf.runInDir(rf.workRepo, "Mise fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "mise trust failed")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if rf.readLog("rex.log") != "" {
			t.Fatalf("rex ran:\n%s", rf.readLog("rex.log"))
		}
	})

	t.Run("worktree-setup runs on host and cleans up on failure", func(t *testing.T) {
		rf := newRemoteFixture(t)
		hookDir := filepath.Join(rf.workRepo, ".agents")
		if err := os.MkdirAll(hookDir, 0o755); err != nil {
			t.Fatalf("mkdir hook dir: %v", err)
		}
		writeExe(t, filepath.Join(hookDir, "worktree-setup"), "#!/bin/sh\nprintf 'hook failure detail\\n' >&2\nexit 7\n")
		gitOutput(t, rf.workRepo, "add", ".agents/worktree-setup")
		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "-m", "add hook")

		_, stderr, code := rf.runInDir(rf.workRepo, "Hook fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "worktree setup failed (")
		assertContains(t, stderr, "(exit 7):")
		assertContains(t, stderr, "hook failure detail")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
	})

	t.Run("worktree-setup falls back to remote repo when absent in worktree", func(t *testing.T) {
		rf := newRemoteFixture(t)
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		gitOutput(t, remoteRepo, "init", "-q")
		gitOutput(t, rf.workRepo, "push", "-q", remoteRepo, "HEAD:refs/heads/base")
		marker := filepath.Join(rf.root, "remote-hook.log")
		hookDir := filepath.Join(remoteRepo, ".agents")
		if err := os.MkdirAll(hookDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		writeExe(t, filepath.Join(hookDir, "worktree-setup"), fmt.Sprintf("#!/bin/sh\npwd > %q\n", marker))

		stdout, stderr, code := rf.runInDir(rf.workRepo, "Repo fallback hook.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		resp := parseLaunchJSON(t, stdout)
		gotPWD, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("read hook marker: %v", err)
		}
		if strings.TrimSpace(string(gotPWD)) != rf.remoteWorktree(resp.Name) {
			t.Errorf("hook pwd = %q, want %q", strings.TrimSpace(string(gotPWD)), rf.remoteWorktree(resp.Name))
		}
	})

	t.Run("missing remote skill cleans up worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		if err := os.RemoveAll(filepath.Join(rf.remoteHome, ".agents", "skills", "tdd")); err != nil {
			t.Fatalf("remove tdd: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Missing skill.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "skills not installed for ")
		assertContains(t, stderr, "tdd")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
	})

	t.Run("remote rex session failure cleans up worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-new-fail-rpi", "1")
		_, stderr, code := rf.runInDir(rf.workRepo, "Rex session fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot find or create the remote Rex session 'subagents' on rpi: Error: no host named rpi")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
	})

	t.Run("remote rex ls failure reports rex error and cleans up worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-ls-fail-rpi", "1")
		_, stderr, code := rf.runInDir(rf.workRepo, "Rex ls fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot find or create the remote Rex session 'subagents' on rpi: Error: no host named rpi")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
	})

	t.Run("cksum mismatch cleans up prompt, worktree, and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		writeExe(t, filepath.Join(rf.remoteBinDir, "cksum"), "#!/bin/sh\nprintf '12345 1\\n'\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Damaged prompt.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "the prompt reached rpi damaged")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("rex window new failure cleans up prompt, worktree, and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-window-new-fail", "simulated rex failure\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Window new fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "rex window new failed")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("SIGTERM during window open cleans up prompt, worktree, and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		marker := filepath.Join(rf.root, "in-rex-new")
		origRex := filepath.Join(rf.binDir, "rex")
		origData, err := os.ReadFile(origRex)
		if err != nil {
			t.Fatalf("read rex stub: %v", err)
		}
		// Pause inside rex window new so SIGTERM interrupts launch before window opens.
		gatePath := filepath.Join(rf.root, "window-new-gate")
		releaseGate := newFIFOGate(t, gatePath)
		stubPIDFile := filepath.Join(rf.root, "window-new.pid")
		t.Cleanup(func() { killRecordedPID(t, stubPIDFile) })
		wrapped := strings.Replace(string(origData),
			"            new)\n",
			fmt.Sprintf("            new)\n                echo $$ > %q\n                : > %q\n                read _ < %q || true\n", stubPIDFile, marker, gatePath),
			1)
		writeExe(t, origRex, wrapped)

		cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		cmd.Stdin = strings.NewReader("Interrupted launch.\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		proc := startCmd(t, cmd, releaseGate)

		waitForFile(t, marker)
		if err := proc.signal(syscall.SIGTERM); err == nil {
			t.Fatalf("expected non-zero exit after SIGTERM; stderr:\n%s", stderr.String())
		}
		if !strings.Contains(stderr.String(), "context canceled") {
			t.Fatalf("launch did not exit from SIGTERM during window open; stderr:\n%s", stderr.String())
		}

		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("SIGTERM during lock wait cleans up worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		holdLaunchLock(t, rf.stateDir)

		marker := filepath.Join(rf.root, "prepared-before-lock")
		hookDir := filepath.Join(rf.workRepo, ".agents")
		if err := os.MkdirAll(hookDir, 0o755); err != nil {
			t.Fatalf("mkdir hook dir: %v", err)
		}
		writeExe(t, filepath.Join(hookDir, "worktree-setup"), fmt.Sprintf("#!/bin/sh\n: > %q\n", marker))
		gitOutput(t, rf.workRepo, "add", ".agents/worktree-setup")
		gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "-m", "hook")

		watcher := newLineWatcher("waiting for another launch to finish")
		cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		cmd.Stdin = strings.NewReader("Interrupted during lock wait.\n")
		cmd.Stderr = watcher
		proc := startCmd(t, cmd)

		select {
		case <-watcher.seen:
		case <-proc.done:
			t.Fatalf("launch exited before waiting for lock: %v; stderr:\n%s", proc.err, watcher.String())
		case <-time.After(testWaitTimeout):
			t.Fatalf("launch did not report waiting for lock; stderr:\n%s", watcher.String())
		}
		if !strings.Contains(watcher.String(), "[subagent] waiting for another launch to finish") {
			t.Fatalf("launch did not report waiting for lock; stderr:\n%s", watcher.String())
		}
		if err := proc.signal(syscall.SIGTERM); err == nil {
			t.Fatalf("expected non-zero exit after SIGTERM during lock wait; stderr:\n%s", watcher.String())
		}
		if strings.Contains(watcher.String(), "has held") {
			t.Fatalf("launch failed by lock timeout instead of SIGTERM:\n%s", watcher.String())
		}
		if !strings.Contains(watcher.String(), "context canceled") {
			t.Fatalf("launch did not exit from SIGTERM during lock wait; stderr:\n%s", watcher.String())
		}

		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("SIGTERM during push cleans up branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		nameFile := filepath.Join(rf.root, "push-subagent.name")
		wrapSSH(t, rf, fmt.Sprintf(`%s
if [ -n "$name" ]; then printf '%%s\n' "$name" > %q; fi`, remoteSubagentNameShell, nameFile))

		localHead := gitOutput(t, rf.workRepo, "rev-parse", "HEAD")
		// Create a fake empty commit in remoteRepo and attach the branch before blocking push,
		// proving Cleanup deletes a branch created mid-push even when git push is killed.
		pushMarker := filepath.Join(rf.root, "in-push")
		pushGate := filepath.Join(rf.root, "push-gate")
		releasePushGate := newFIFOGate(t, pushGate)
		pushStubPIDFile := filepath.Join(rf.root, "receive-pack.pid")
		t.Cleanup(func() { killRecordedPID(t, pushStubPIDFile) })
		remoteRepo := filepath.Join(rf.remoteHome, "work")
		writeExe(t, filepath.Join(rf.remoteBinDir, "git-receive-pack"), fmt.Sprintf(`#!/bin/sh
set -eu
echo $$ > %q
branch=$(cat %q)
git -C %q fetch -q %q HEAD
git -C %q branch "$branch" %q
: > %q
read _ < %q || true
`, pushStubPIDFile, nameFile, remoteRepo, rf.workRepo, remoteRepo, localHead, pushMarker, pushGate))

		cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		cmd.Stdin = strings.NewReader("Interrupted during push.\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		proc := startCmd(t, cmd, releasePushGate)

		waitForFile(t, pushMarker)
		if err := proc.signal(syscall.SIGTERM); err == nil {
			t.Fatalf("expected non-zero exit after SIGTERM during push; stderr:\n%s", stderr.String())
		}
		if !strings.Contains(stderr.String(), "signal: killed") && !strings.Contains(stderr.String(), "context canceled") {
			t.Fatalf("launch did not fail from SIGTERM during push; stderr:\n%s", stderr.String())
		}

		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("unreadable rex window output names host and keeps prompt", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-window-new-bad", "not json\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Bad remote window output.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "cannot read rex window new output")
		assertContains(t, stderr, "prompt file kept on rpi at ")

		entries, err := os.ReadDir(rf.tmpDir)
		if err != nil {
			t.Fatalf("readdir tmpdir: %v", err)
		}
		var kept []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "subagent-prompt.") {
				kept = append(kept, filepath.Join(rf.tmpDir, e.Name()))
			}
		}
		if len(kept) != 1 {
			t.Fatalf("expected 1 kept remote prompt file, got %v", kept)
		}
		assertContains(t, stderr, kept[0])
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("expected no state records, got %+v", recs)
		}
	})

	t.Run("failed return route enrollment returns error naming open window", func(t *testing.T) {
		rf := newRemoteFixture(t)
		senders := filepath.Join(rf.stateDir, "recado", "relay", "rpi.senders")
		if err := os.MkdirAll(senders, 0o755); err != nil {
			t.Fatalf("block return route senders file: %v", err)
		}
		_, stderr, code := rf.runInDir(rf.workRepo, "Return route enrollment fails.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatalf("expected non-zero exit")
		}
		assertContains(t, stderr, "relay return route failed:")
		assertContains(t, stderr, "win-1")
		assertContains(t, stderr, "blk-1")
		rec := rf.onlyRecord()
		if !rec.BriefRead {
			t.Errorf("expected BriefRead=true before return route message")
		}
	})
}

func TestRemoteLaunchCleanupFailureNamesLeftovers(t *testing.T) {
	rf := newRemoteFixture(t)
	hookDir := filepath.Join(rf.workRepo, ".agents")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatalf("mkdir hook dir: %v", err)
	}
	writeExe(t, filepath.Join(hookDir, "worktree-setup"),
		"#!/bin/sh\n: > \"$FIXTURE_DIR/ssh-fail-pi-ssh\"\nprintf 'hook failure detail\\n' >&2\nexit 7\n")
	gitOutput(t, rf.workRepo, "add", ".agents/worktree-setup")
	gitOutput(t, rf.workRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "-m", "add hook")

	_, stderr, code := rf.runInDir(rf.workRepo, "Hook fail.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code == 0 {
		t.Fatalf("expected non-zero exit")
	}
	assertContains(t, stderr, "worktree setup failed")
	personalDir := filepath.Join(rf.remoteHome, "personal")
	entries, err := os.ReadDir(personalDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected leftover remote worktree in %s, got %v (err %v)", personalDir, entries, err)
	}
	worktree := filepath.Join(personalDir, entries[0].Name())
	branch := strings.TrimPrefix(entries[0].Name(), "work-")

	var cleanupLines []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "cleanup failed") {
			cleanupLines = append(cleanupLines, line)
		}
	}
	if len(cleanupLines) != 1 {
		t.Fatalf("expected one cleanup failure line, got %v\nfull stderr:\n%s", cleanupLines, stderr)
	}
	line := cleanupLines[0]
	assertContains(t, line, "rpi")
	assertContains(t, line, worktree)
	assertContains(t, line, branch)
}

func TestRemoteLaunchWindowNewFailureAfterOpenKeepsResources(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lsFails bool
	}{
		{name: "window still listed"},
		{name: "rex cannot list windows", lsFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := newRemoteFixture(t)
			rf.writeFixtureFile("rex-skip-child", "1")
			rexPath := filepath.Join(rf.binDir, "rex")
			data, err := os.ReadFile(rexPath)
			if err != nil {
				t.Fatalf("read rex stub: %v", err)
			}
			marker := `printf '{"window_id":"win-%s","block_ids":["blk-%s"]}\n' "$n" "$n"`
			if !strings.Contains(string(data), marker) {
				t.Fatal("rex stub missing window JSON printf")
			}
			wrapped := strings.Replace(string(data), marker, `printf 'Error: connection lost\n' >&2; exit 1`, 1)
			if tc.lsFails {
				lsMarker := "        wsub=\"${1:-}\"\n        case \"$wsub\" in"
				if !strings.Contains(wrapped, lsMarker) {
					t.Fatal("rex stub missing window case")
				}
				wrapped = strings.Replace(wrapped, lsMarker,
					"        wsub=\"${1:-}\"\n        if [ \"$wsub\" = \"ls\" ]; then exit 1; fi\n        case \"$wsub\" in", 1)
			}
			writeExe(t, rexPath, wrapped)

			_, stderr, code := rf.runInDir(rf.workRepo, "Brief.\n",
				"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
			if code == 0 {
				t.Fatalf("expected non-zero exit")
			}
			assertContains(t, stderr, "rex window new failed")
			assertContains(t, stderr, "connection lost")
			if tc.lsFails {
				assertContains(t, stderr, "cannot confirm")
			} else {
				assertContains(t, stderr, "still open on rpi")
			}

			personalDir := filepath.Join(rf.remoteHome, "personal")
			entries, err := os.ReadDir(personalDir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected kept remote worktree in %s, got %v (err %v)", personalDir, entries, err)
			}
			worktree := filepath.Join(personalDir, entries[0].Name())
			branch := strings.TrimPrefix(entries[0].Name(), "work-")
			assertContains(t, stderr, worktree)
			assertContains(t, stderr, branch)

			refs := gitOutput(t, filepath.Join(rf.remoteHome, "work"), "for-each-ref", "--format=%(refname:short)", "refs/heads")
			assertContains(t, refs, branch)

			tmpEntries, err := os.ReadDir(rf.tmpDir)
			if err != nil {
				t.Fatalf("readdir tmpdir: %v", err)
			}
			var kept []string
			for _, e := range tmpEntries {
				if strings.HasPrefix(e.Name(), "subagent-prompt.") {
					kept = append(kept, filepath.Join(rf.tmpDir, e.Name()))
				}
			}
			if len(kept) != 1 {
				t.Fatalf("expected kept remote prompt file, got %v", kept)
			}
			assertContains(t, stderr, kept[0])
			if recs := rf.readRecords(); len(recs) != 0 {
				t.Fatalf("expected no state records, got %+v", recs)
			}
		})
	}
}

func TestRemoteLaunchSignalAfterWindowOpenKeepsResources(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.writeFixtureFile("rex-skip-child", "1")
	releaseGate := newFIFOGate(t, filepath.Join(rf.root, "rex-gate"))
	rexPath := filepath.Join(rf.binDir, "rex")
	data, err := os.ReadFile(rexPath)
	if err != nil {
		t.Fatalf("read rex stub: %v", err)
	}
	marker := `printf '{"window_id":"win-%s","block_ids":["blk-%s"]}\n' "$n" "$n"`
	if !strings.Contains(string(data), marker) {
		t.Fatal("rex stub missing window JSON printf")
	}
	wrapped := strings.Replace(string(data), marker,
		`: > "$FIXTURE_DIR/rex-opened"`+"\n                read -r _ < \"$FIXTURE_DIR/rex-gate\" || true\n                "+marker, 1)
	writeExe(t, rexPath, wrapped)

	cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "signal-open")
	cmd.Dir = rf.workRepo
	cmd.Env = rf.buildEnv()
	cmd.Stdin = strings.NewReader("Signal after window opened.\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	proc := startCmd(t, cmd, releaseGate)

	waitForFile(t, filepath.Join(rf.root, "rex-opened"))
	if err := proc.signal(syscall.SIGINT); err == nil {
		t.Fatalf("expected non-zero exit after SIGINT")
	}

	out := stderr.String()
	assertContains(t, out, "rex window new canceled")
	assertContains(t, out, "still open on rpi")

	personalDir := filepath.Join(rf.remoteHome, "personal")
	entries, err := os.ReadDir(personalDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected kept remote worktree in %s, got %v (err %v)", personalDir, entries, err)
	}
	worktree := filepath.Join(personalDir, entries[0].Name())
	branch := strings.TrimPrefix(entries[0].Name(), "work-")
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		t.Fatalf("expected kept remote worktree %s, stat err=%v", worktree, err)
	}
	assertContains(t, out, worktree)
	assertContains(t, out, branch)
	refs := gitOutput(t, filepath.Join(rf.remoteHome, "work"), "for-each-ref", "--format=%(refname:short)", "refs/heads")
	assertContains(t, refs, branch)

	tmpEntries, err := os.ReadDir(rf.tmpDir)
	if err != nil {
		t.Fatalf("readdir tmpdir: %v", err)
	}
	var kept []string
	for _, e := range tmpEntries {
		if strings.HasPrefix(e.Name(), "subagent-prompt.") {
			kept = append(kept, filepath.Join(rf.tmpDir, e.Name()))
		}
	}
	if len(kept) != 1 {
		t.Fatalf("expected kept remote prompt file, got %v", kept)
	}
	assertContains(t, out, kept[0])
	if recs := rf.readRecords(); len(recs) != 0 {
		t.Fatalf("expected no state records, got %+v", recs)
	}
}

func TestRemoteLaunchSpecialCharsInPathAndItem(t *testing.T) {
	rf := newRemoteFixture(t)

	// Remove default work repo so only the special-chars repo is used.
	specialRel := filepath.Join(`my "dir" 'one' $x`, `work 'repo' "$y"`)
	specialRepo := filepath.Join(rf.home, specialRel)
	if err := os.MkdirAll(specialRepo, 0o755); err != nil {
		t.Fatalf("mkdir special repo: %v", err)
	}
	initGitRepo(t, specialRepo)

	hookDir := filepath.Join(specialRepo, ".agents")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatalf("mkdir hook dir: %v", err)
	}
	hookOut := filepath.Join(rf.root, "special-hook.txt")
	writeExe(t, filepath.Join(hookDir, "worktree-setup"), fmt.Sprintf("#!/bin/sh\npwd > %q\n", hookOut))
	gitOutput(t, specialRepo, "add", ".agents/worktree-setup")
	gitOutput(t, specialRepo, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "-m", "hook")

	item := `feat "a" 'b' $c`
	stdout, stderr, code := rf.runInDir(specialRepo, "Special chars brief with $var and 'quotes'.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", item, "--cwd", specialRepo)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}

	resp := parseLaunchJSON(t, stdout)
	wantLocalReport := filepath.Join(specialRepo, ".agents", "reports", item+"-build.md")
	if resp.Report != wantLocalReport {
		t.Errorf("report = %q, want %q", resp.Report, wantLocalReport)
	}

	wantRemoteWT := filepath.Join(rf.remoteHome, "personal", filepath.Base(specialRepo)+"-"+resp.Name)
	if _, err := os.Stat(wantRemoteWT); err != nil {
		t.Fatalf("remote worktree missing at %s: %v", wantRemoteWT, err)
	}
	gotHookPWD, err := os.ReadFile(hookOut)
	if err != nil {
		t.Fatalf("read special hook output: %v", err)
	}
	if strings.TrimSpace(string(gotHookPWD)) != wantRemoteWT {
		t.Errorf("hook pwd = %q, want %q", strings.TrimSpace(string(gotHookPWD)), wantRemoteWT)
	}

	wantRemoteReport := filepath.Join(rf.remoteHome, specialRel, ".agents", "reports", item+"-build.md")
	prompt := rf.readLog("prompt.md")
	assertContains(t, prompt, wantRemoteReport)
	assertContains(t, prompt, "Special chars brief with $var and 'quotes'.")

	rec := rf.onlyRecord()
	if rec.Main != specialRepo || rec.CWD != wantRemoteWT || rec.RemoteReport != wantRemoteReport || rec.Item != item {
		t.Fatalf("unexpected special-chars record: %+v", rec)
	}
}

func completionCommand(t *testing.T, prompt string) string {
	t.Helper()
	const prefix = `recado send "$RECADO_MANAGER" --kind complete`
	var found []string
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, prefix) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("prompt has %d completion commands, want 1:\n%s", len(found), prompt)
	}
	return found[0]
}

func readOutboxEnvelopes(t *testing.T, stateDir string) []envelope.Envelope {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "outbox.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	var envs []envelope.Envelope
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		env, err := envelope.Decode([]byte(line))
		if err != nil {
			t.Fatalf("decode outbox line %d: %v", i+1, err)
		}
		envs = append(envs, env)
	}
	return envs
}

func runCompletionCommand(t *testing.T, stateDir, command, addr, manager string) (string, error) {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + filepath.Dir(binaryPath) + ":/usr/bin:/bin",
		"HOME=" + home,
		"RECADO_STATE_DIR=" + stateDir,
		"XDG_CONFIG_HOME=" + filepath.Join(t.TempDir(), "config"),
		"RECADO_ADDR=" + addr,
		"RECADO_MANAGER=" + manager,
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRemoteLaunchPromptAttachesReportAndWarnsAboutReportPath(t *testing.T) {
	rf := newRemoteFixture(t)
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	rec := rf.onlyRecord()
	prompt := rf.readLog("prompt.md")

	sendLine := completionCommand(t, prompt)
	wantFileArg := " --file " + rec.RemoteReport + " "
	if !strings.Contains(sendLine, wantFileArg) {
		t.Fatalf("completion command = %q, want %q", sendLine, wantFileArg)
	}
	assertContains(t, sendLine, "--meta report="+rec.Report)
	assertContains(t, prompt, "The --meta report= path is on the launching machine, where fetch and wait copy the report; the completion command attaches the report itself, and fails when the report file is missing, so write it first.")

	var askLines []string
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, `recado ask "$RECADO_MANAGER"`) {
			askLines = append(askLines, line)
		}
	}
	if len(askLines) != 1 {
		t.Fatalf("prompt has %d ask commands, want 1", len(askLines))
	}
	if strings.Contains(askLines[0], "--file") {
		t.Fatalf("ask command changed: %q", askLines[0])
	}

	assertNotContains(t, stderr, "update recado")
}

func TestLocalLaunchPromptUnchangedByReportAttachment(t *testing.T) {
	f := newFixture(t)
	stdout, stderr, code := f.runWithStdin("Build the widget.\n",
		"launch", "--host", "local", "--stage", "build", "--item", "widget")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	resp := parseLaunchJSON(t, stdout)
	prompt := f.readLog("prompt.md")

	sendLine := completionCommand(t, prompt)
	wantSend := `recado send "$RECADO_MANAGER" --kind complete --meta item=widget --meta stage=build --meta report=` + resp.Report +
		` "[` + resp.Name + ` · widget · build] TASK COMPLETE: <one line>"`
	if sendLine != wantSend {
		t.Fatalf("local completion command = %q, want %q", sendLine, wantSend)
	}
	assertNotContains(t, prompt, "--file")
	assertNotContains(t, prompt, "on the launching machine")
	wantAsk := `recado ask "$RECADO_MANAGER" "[` + resp.Name + ` · widget · build] QUESTION: <question>"`
	assertContains(t, prompt, wantAsk)
}

func TestRemoteCompletionCommandAttachesReportToOutbox(t *testing.T) {
	t.Run("report present with a quote and space in its path", func(t *testing.T) {
		rf := newRemoteFixture(t)
		stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the quoted widget.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", `widget "q" it's`)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		parseLaunchJSON(t, stdout)
		rec := rf.onlyRecord()
		if !strings.ContainsAny(rec.RemoteReport, " \"'") {
			t.Fatalf("remote report path %q lacks a space or quote", rec.RemoteReport)
		}
		command := completionCommand(t, rf.readLog("prompt.md"))

		content := []byte("Remote report body.\n")
		if err := os.MkdirAll(filepath.Dir(rec.RemoteReport), 0o755); err != nil {
			t.Fatalf("mkdir report dir: %v", err)
		}
		if err := os.WriteFile(rec.RemoteReport, content, 0o644); err != nil {
			t.Fatalf("write report: %v", err)
		}

		stateDir := filepath.Join(t.TempDir(), "state")
		if out, err := runCompletionCommand(t, stateDir, command, rec.Name, rec.Caller); err != nil {
			t.Fatalf("completion command failed: %v\n%s", err, out)
		}
		envs := readOutboxEnvelopes(t, stateDir)
		if len(envs) != 1 {
			t.Fatalf("outbox has %d envelopes, want 1", len(envs))
		}
		env := envs[0]
		if env.Kind != "complete" {
			t.Fatalf("kind = %q, want complete", env.Kind)
		}
		if env.Meta["report"] != rec.Report {
			t.Fatalf("meta report = %q, want launching path %q", env.Meta["report"], rec.Report)
		}
		if len(env.Attachments) != 1 {
			t.Fatalf("attachments = %d, want 1", len(env.Attachments))
		}
		if got := string(env.Attachments[0].Data); got != string(content) {
			t.Fatalf("attached report = %q, want %q", got, content)
		}
	})

	t.Run("missing report fails and leaves outbox empty", func(t *testing.T) {
		rf := newRemoteFixture(t)
		stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the missing report widget.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "missing")
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		parseLaunchJSON(t, stdout)
		rec := rf.onlyRecord()
		command := completionCommand(t, rf.readLog("prompt.md"))
		stateDir := filepath.Join(t.TempDir(), "state")

		out, err := runCompletionCommand(t, stateDir, command, rec.Name, rec.Caller)
		if err == nil {
			t.Fatalf("completion without report succeeded:\n%s", out)
		}
		if envs := readOutboxEnvelopes(t, stateDir); len(envs) != 0 {
			t.Fatalf("outbox has %d envelopes after missing report, want 0", len(envs))
		}
	})
}

func TestRemoteCompletionCommandAttachesUpdatedReportOnFollowUp(t *testing.T) {
	rf := newRemoteFixture(t)
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build the follow-up widget.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "followup")
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	rec := rf.onlyRecord()
	command := completionCommand(t, rf.readLog("prompt.md"))
	if err := os.MkdirAll(filepath.Dir(rec.RemoteReport), 0o755); err != nil {
		t.Fatalf("mkdir report dir: %v", err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")

	first := []byte("First report.\n")
	if err := os.WriteFile(rec.RemoteReport, first, 0o644); err != nil {
		t.Fatalf("write first report: %v", err)
	}
	if out, err := runCompletionCommand(t, stateDir, command, rec.Name, rec.Caller); err != nil {
		t.Fatalf("first completion failed: %v\n%s", err, out)
	}

	second := []byte("Updated report after follow-up.\n")
	if err := os.WriteFile(rec.RemoteReport, second, 0o644); err != nil {
		t.Fatalf("write updated report: %v", err)
	}
	if out, err := runCompletionCommand(t, stateDir, command, rec.Name, rec.Caller); err != nil {
		t.Fatalf("follow-up completion failed: %v\n%s", err, out)
	}

	envs := readOutboxEnvelopes(t, stateDir)
	if len(envs) != 2 {
		t.Fatalf("outbox has %d envelopes, want 2", len(envs))
	}
	for i, want := range [][]byte{first, second} {
		if len(envs[i].Attachments) != 1 {
			t.Fatalf("message %d attachments = %d, want 1", i+1, len(envs[i].Attachments))
		}
		if got := string(envs[i].Attachments[0].Data); got != string(want) {
			t.Fatalf("message %d attached report = %q, want %q", i+1, got, want)
		}
	}
}

func TestLaunchRemoteReturnAddress(t *testing.T) {
	t.Parallel()

	t.Run("refuses a caller on another installation before enrolling", func(t *testing.T) {
		rf := newRemoteFixture(t)
		const caller = "recado+upstream://laptop/bob"
		rf.setEnv("RECADO_ADDR", caller)
		_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "relay return route failed: sender must be local for remote send: "+caller)
		assertContains(t, stderr, "remote window win-1 (blk-1) on rpi is open")
		assertNoReturnRouteEnrolled(t, rf)
		assertNotContains(t, rf.readLog("recado.log"), "whoami --upstream")
	})

	t.Run("refuses a machine removed from machines.toml before enrolling", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rewriteMachinesAtPromptRead(t, rf, "[self]\nid = \"testinstallationid\"\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, `relay return route failed: unknown machine "rpi" (configured: none configured)`)
		assertContains(t, stderr, "remote window win-1 (blk-1) on rpi is open")
		assertNoReturnRouteEnrolled(t, rf)
	})

	t.Run("refuses damaged machines.toml before enrolling", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rewriteMachinesAtPromptRead(t, rf, "[[[ not toml\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "relay return route failed: ")
		assertContains(t, stderr, `machines.toml:1: invalid table "[[[ not toml"`)
		assertContains(t, stderr, "remote window win-1 (blk-1) on rpi is open")
		assertNoReturnRouteEnrolled(t, rf)
	})

	t.Run("fails before touching the host when recado cannot give one", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeMachinesTOML(`
self = {}

[machines.rpi]
kind = "ssh"
target = "pi-ssh"
`)
		_, stderr, code := rf.runInDir(rf.workRepo, "Build.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		if code == 0 {
			t.Fatal("expected non-zero exit")
		}
		assertContains(t, stderr, "recado whoami --upstream cannot give the caller's return address: installation id:")
		assertContains(t, stderr, "self has no id")
		assertNotContains(t, rf.readLog("ssh.log"), "git-receive-pack")
	})
}
