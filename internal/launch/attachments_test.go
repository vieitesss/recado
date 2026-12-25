package launch_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func remoteStateRoot(rf *remoteFixture) string {
	return filepath.Join(rf.remoteHome, ".local", "state", "recado")
}

func remoteFilesDir(rf *remoteFixture, name string) string {
	return filepath.Join(remoteStateRoot(rf), "files", name)
}

func launchRemoteWithFiles(t *testing.T, rf *remoteFixture, item string, files ...string) launchResponse {
	t.Helper()
	args := []string{"launch", "--host", "rpi", "--stage", "build", "--item", item}
	for _, file := range files {
		args = append(args, "--file", file)
	}
	stdout, stderr, code := rf.runInDir(rf.workRepo, "Build "+item+".\n", args...)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	return parseLaunchJSON(t, stdout)
}

func writeAttachment(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLaunchFileValidation(t *testing.T) {
	t.Run("missing unreadable non-regular and oversize fail before local work", func(t *testing.T) {
		unreadable := writeAttachment(t, t.TempDir(), "secret.txt", "secret\n")
		if os.Geteuid() != 0 {
			if err := os.Chmod(unreadable, 0o000); err != nil {
				t.Fatal(err)
			}
		}
		dirPath := filepath.Join(t.TempDir(), "folder")
		if err := os.Mkdir(dirPath, 0o755); err != nil {
			t.Fatal(err)
		}
		bigPath := filepath.Join(t.TempDir(), "big.bin")
		if err := os.WriteFile(bigPath, bytes.Repeat([]byte("x"), (5<<20)+1), 0o644); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name   string
			file   string
			skip   bool
			reason string
		}{
			{name: "missing", file: filepath.Join(t.TempDir(), "absent.txt"), reason: "absent.txt"},
			{name: "unreadable", file: unreadable, skip: os.Geteuid() == 0, reason: "secret.txt"},
			{name: "directory", file: dirPath, reason: "folder is not a regular file"},
			{name: "oversize", file: bigPath, reason: "5 MB limit"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if tc.skip {
					t.Skip("root can read mode 000 files")
				}
				f := newFixture(t)
				_, stderr, code := f.runWithStdin("Attach one.\n",
					"launch", "--host", "local", "--stage", "build", "--item", "widget", "--file", tc.file)
				if code == 0 {
					t.Fatalf("expected launch failure")
				}
				assertContains(t, stderr, tc.reason)
				if recs := f.readRecords(); len(recs) != 0 {
					t.Fatalf("validation failure wrote records: %+v", recs)
				}
				if f.readLog("rex.log") != "" || f.readLog("prompt.md") != "" {
					t.Fatalf("validation failure opened rex or wrote a prompt")
				}
			})
		}
	})

	t.Run("remote validation failures run no ssh", func(t *testing.T) {
		rf := newRemoteFixture(t)
		bigPath := filepath.Join(t.TempDir(), "big.bin")
		if err := os.WriteFile(bigPath, bytes.Repeat([]byte("x"), 5<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		smallPath := writeAttachment(t, t.TempDir(), "small.txt", "small\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Too much.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", smallPath, "--file", bigPath)
		if code == 0 {
			t.Fatalf("expected launch failure")
		}
		assertContains(t, stderr, "big.bin")
		assertContains(t, stderr, "5 MB limit")
		if rf.readLog("ssh.log") != "" {
			t.Fatalf("validation failure ran ssh:\n%s", rf.readLog("ssh.log"))
		}
		if rf.readLog("rex.log") != "" || rf.readLog("prompt.md") != "" {
			t.Fatalf("validation failure opened rex or wrote a prompt")
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("validation failure wrote records: %+v", recs)
		}
	})

	t.Run("exactly five megabytes total is accepted", func(t *testing.T) {
		f := newFixture(t)
		path := writeAttachment(t, t.TempDir(), "limit.bin", string(bytes.Repeat([]byte("x"), 5<<20)))
		_, stderr, code := f.runWithStdin("At the limit.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget", "--file", path)
		if code != 0 {
			t.Fatalf("launch at limit exit = %d, stderr:\n%s", code, stderr)
		}
	})
}

func TestLaunchFileRelativeAndRepeatable(t *testing.T) {
	rf := newRemoteFixture(t)
	invokeDir := filepath.Join(rf.root, "invoke")
	absFile := writeAttachment(t, filepath.Join(rf.root, "elsewhere"), "whole.txt", "whole\n")
	if err := os.MkdirAll(invokeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeAttachment(t, invokeDir, "notes.md", "from invocation dir\n")

	stdout, stderr, code := rf.runInDir(invokeDir, "Attach both.\n",
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", rf.workRepo,
		"--file", "notes.md", "--file", absFile)
	if code != 0 {
		t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
	}
	parseLaunchJSON(t, stdout)
	rec := rf.onlyRecord()
	wantDir := remoteFilesDir(rf, rec.Name)
	if rec.RemoteFiles != wantDir {
		t.Fatalf("record remote_files = %q, want %q", rec.RemoteFiles, wantDir)
	}
	if got := readFileString(t, filepath.Join(wantDir, "notes.md")); got != "from invocation dir\n" {
		t.Fatalf("notes.md = %q", got)
	}
	if got := readFileString(t, filepath.Join(wantDir, "whole.txt")); got != "whole\n" {
		t.Fatalf("whole.txt = %q", got)
	}
	prompt := rf.readLog("prompt.md")
	wantBlock := fmt.Sprintf("Attachments on this machine:\nnotes.md → %s\n%s → %s\n\nAttach both.\n",
		filepath.Join(wantDir, "notes.md"), absFile, filepath.Join(wantDir, "whole.txt"))
	assertContains(t, prompt, wantBlock)
	if !strings.HasSuffix(prompt, "\n\nAttach both.\n") {
		t.Fatalf("brief was not left unchanged at the end of the prompt:\n%s", prompt)
	}
}

func TestRemoteLaunchCopiesFiles(t *testing.T) {
	t.Run("stores binary and special names owner-only and lists them in prompt", func(t *testing.T) {
		rf := newRemoteFixture(t)
		attachDir := filepath.Join(rf.root, "attach")
		if err := os.MkdirAll(attachDir, 0o755); err != nil {
			t.Fatal(err)
		}
		binary := []byte{0, 1, 2, 255, '\n', '-', 'x'}
		if err := os.WriteFile(filepath.Join(attachDir, "binary.dat"), binary, 0o644); err != nil {
			t.Fatal(err)
		}
		weirdName := `-dash "q" 's' space.bin`
		if err := os.WriteFile(filepath.Join(attachDir, weirdName), []byte("weird\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := rf.runInDir(attachDir, "Send files.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--cwd", rf.workRepo,
			"--file", "binary.dat", "--file="+weirdName)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		parseLaunchJSON(t, stdout)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		if rec.RemoteFiles != dir {
			t.Fatalf("record remote_files = %q, want %q", rec.RemoteFiles, dir)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read remote files dir: %v", err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if len(names) != 2 {
			t.Fatalf("remote files = %v, want 2", names)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "binary.dat")); err != nil || !bytes.Equal(got, binary) {
			t.Fatalf("binary.dat = %v, err=%v", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, weirdName)); err != nil || string(got) != "weird\n" {
			t.Fatalf("%s = %q, err=%v", weirdName, got, err)
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("files dir mode = %o, want 700", dirInfo.Mode().Perm())
		}
		fileInfo, err := os.Stat(filepath.Join(dir, weirdName))
		if err != nil {
			t.Fatal(err)
		}
		if fileInfo.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = %o, want 600", fileInfo.Mode().Perm())
		}
		filesRootInfo, err := os.Stat(filepath.Dir(dir))
		if err != nil {
			t.Fatal(err)
		}
		if filesRootInfo.Mode().Perm() != 0o700 {
			t.Fatalf("files root mode = %o, want 700", filesRootInfo.Mode().Perm())
		}
		prompt := rf.readLog("prompt.md")
		assertContains(t, prompt, fmt.Sprintf("binary.dat → %s", filepath.Join(dir, "binary.dat")))
		assertContains(t, prompt, fmt.Sprintf("%s → %s", weirdName, filepath.Join(dir, weirdName)))
	})

	for _, tc := range []struct {
		name     string
		env      string
		envVal   func(rf *remoteFixture) string
		stateDir func(rf *remoteFixture) string
	}{
		{
			name: "RECADO_STATE_DIR overrides the state directory",
			env:  "SSH_STUB_RECADO_STATE_DIR",
			envVal: func(rf *remoteFixture) string {
				return filepath.Join(rf.root, "custom-state")
			},
			stateDir: func(rf *remoteFixture) string {
				return filepath.Join(rf.root, "custom-state")
			},
		},
		{
			name: "XDG_STATE_HOME selects the state directory",
			env:  "SSH_STUB_XDG_STATE_HOME",
			envVal: func(rf *remoteFixture) string {
				return filepath.Join(rf.root, "custom-xdg")
			},
			stateDir: func(rf *remoteFixture) string {
				return filepath.Join(rf.root, "custom-xdg", "recado")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rf := newRemoteFixture(t)
			rf.setEnv(tc.env, tc.envVal(rf))
			file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
			launchRemoteWithFiles(t, rf, "widget", file)
			rec := rf.onlyRecord()
			wantDir := filepath.Join(tc.stateDir(rf), "files", rec.Name)
			if rec.RemoteFiles != wantDir {
				t.Fatalf("record remote_files = %q, want %q", rec.RemoteFiles, wantDir)
			}
			if got := readFileString(t, filepath.Join(wantDir, "note.md")); got != "note\n" {
				t.Fatalf("note.md = %q", got)
			}
			assertContains(t, rf.readLog("prompt.md"), fmt.Sprintf("%s → %s", file, filepath.Join(wantDir, "note.md")))
		})
	}

	t.Run("damaged copy fails and cleans up", func(t *testing.T) {
		rf := newRemoteFixture(t)
		writeExe(t, filepath.Join(rf.remoteBinDir, "cksum"), "#!/bin/sh\nprintf '12345 1\\n'\n")
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		stdout, stderr, code := rf.runInDir(rf.workRepo, "Damaged.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch failure, stdout=%s", stdout)
		}
		assertContains(t, stderr, "attachment "+file+" reached rpi damaged; launch again")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err == nil && len(entries) != 0 {
			t.Fatalf("damaged copy left files dirs: %v", entries)
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("damaged copy wrote records: %+v", recs)
		}
	})

	t.Run("duplicate basenames keep distinct extensions and names", func(t *testing.T) {
		rf := newRemoteFixture(t)
		base := t.TempDir()
		first := writeAttachment(t, filepath.Join(base, "a"), "notes.txt", "first\n")
		second := writeAttachment(t, filepath.Join(base, "b"), "notes.txt", "second\n")
		third := writeAttachment(t, filepath.Join(base, "c"), "notes.txt", "third\n")
		unique := writeAttachment(t, filepath.Join(base, "d"), "only.md", "unique\n")
		launchRemoteWithFiles(t, rf, "widget", first, second, third, unique)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		for name, want := range map[string]string{
			"notes.txt":   "first\n",
			"notes-2.txt": "second\n",
			"notes-3.txt": "third\n",
			"only.md":     "unique\n",
		} {
			if got := readFileString(t, filepath.Join(dir, name)); got != want {
				t.Fatalf("%s = %q, want %q", name, got, want)
			}
		}
		prompt := rf.readLog("prompt.md")
		for _, line := range []string{
			fmt.Sprintf("%s → %s", first, filepath.Join(dir, "notes.txt")),
			fmt.Sprintf("%s → %s", second, filepath.Join(dir, "notes-2.txt")),
			fmt.Sprintf("%s → %s", third, filepath.Join(dir, "notes-3.txt")),
			fmt.Sprintf("%s → %s", unique, filepath.Join(dir, "only.md")),
		} {
			assertContains(t, prompt, line)
		}
	})

	t.Run("names differing only in case do not overwrite each other", func(t *testing.T) {
		rf := newRemoteFixture(t)
		base := t.TempDir()
		upper := writeAttachment(t, filepath.Join(base, "a"), "Report.md", "upper\n")
		lower := writeAttachment(t, filepath.Join(base, "b"), "report.md", "lower\n")
		launchRemoteWithFiles(t, rf, "widget", upper, lower)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		if got := readFileString(t, filepath.Join(dir, "Report.md")); got != "upper\n" {
			t.Fatalf("Report.md = %q, want upper", got)
		}
		if got := readFileString(t, filepath.Join(dir, "report-2.md")); got != "lower\n" {
			t.Fatalf("report-2.md = %q, want lower", got)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		slices.Sort(names)
		if want := []string{"Report.md", "report-2.md"}; !slices.Equal(names, want) {
			t.Fatalf("remote files = %q, want %q", names, want)
		}
		prompt := rf.readLog("prompt.md")
		assertContains(t, prompt, fmt.Sprintf("%s → %s", upper, filepath.Join(dir, "Report.md")))
		assertContains(t, prompt, fmt.Sprintf("%s → %s", lower, filepath.Join(dir, "report-2.md")))
	})
}

func TestLaunchFileLocalLaunchLeavesPromptUnchanged(t *testing.T) {
	t.Run("local launch accepts file without copying or prompt changes", func(t *testing.T) {
		f := newFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		stdout, stderr, code := f.runWithStdin("Local file.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget", "--file", file)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		parseLaunchJSON(t, stdout)
		prompt := f.readLog("prompt.md")
		assertNotContains(t, prompt, "Attachments on this machine:")
		assertNotContains(t, prompt, file)
		assertContains(t, prompt, "Local file.")
		rec := f.onlyRecord()
		if rec.RemoteFiles != "" {
			t.Fatalf("local launch recorded remote_files %q", rec.RemoteFiles)
		}
		filesDir := filepath.Join(f.stateDir, "recado", "files")
		if _, err := os.Stat(filesDir); !os.IsNotExist(err) {
			t.Fatalf("local launch copied files into %s (stat err=%v)", filesDir, err)
		}
		if got := readFileString(t, file); got != "note\n" {
			t.Fatalf("source file changed: %q", got)
		}
	})

	t.Run("launch without file leaves prompt unchanged", func(t *testing.T) {
		f := newFixture(t)
		_, stderr, code := f.runWithStdin("No file.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget")
		if code != 0 {
			t.Fatalf("launch without --file exit = %d, stderr:\n%s", code, stderr)
		}
		prompt := f.readLog("prompt.md")
		assertNotContains(t, prompt, "Attachments on this machine:")
		if !strings.HasSuffix(prompt, "No file.\n") {
			t.Fatalf("prompt without --file changed brief ending:\n%s", prompt)
		}
	})
}

func TestLaunchFileFailedOrInterruptedCleansUp(t *testing.T) {
	t.Run("window new failure deletes copied files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-window-new-fail", "simulated rex failure\n")
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Window fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch failure")
		}
		assertContains(t, stderr, "rex window new failed")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err == nil && len(entries) != 0 {
			t.Fatalf("failed launch left files dirs: %v", entries)
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("failed launch wrote records: %+v", recs)
		}
	})

	t.Run("interrupt during copy deletes copied files worktree and branch", func(t *testing.T) {
		rf := newRemoteFixture(t)
		marker := filepath.Join(rf.root, "in-copy")
		gatePath := filepath.Join(rf.root, "copy-gate")
		releaseGate := newFIFOGate(t, gatePath)
		pidFile := filepath.Join(rf.root, "copy-ssh.pid")
		t.Cleanup(func() { killRecordedPID(t, pidFile) })
		sshPath := filepath.Join(rf.binDir, "ssh")
		orig, err := os.ReadFile(sshPath)
		if err != nil {
			t.Fatal(err)
		}
		writeExe(t, sshPath, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *'cat > \"$1\" && chmod 600'*)\necho $$ > %q\n: > %q\nread _ < %q || true\n;;\nesac\n%s",
			pidFile, marker, gatePath, strings.TrimPrefix(string(orig), "#!/bin/sh\n")))

		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		cmd.Stdin = strings.NewReader("Interrupted copy.\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		proc := startCmd(t, cmd, releaseGate)

		waitForFile(t, marker)
		if err := proc.signal(syscall.SIGTERM); err == nil {
			t.Fatalf("expected non-zero exit after SIGTERM; stderr:\n%s", stderr.String())
		}
		if !strings.Contains(stderr.String(), "context canceled") && !strings.Contains(stderr.String(), "killed") {
			t.Fatalf("launch did not fail from SIGTERM during copy; stderr:\n%s", stderr.String())
		}
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err == nil && len(entries) != 0 {
			t.Fatalf("interrupted copy left files dirs: %v", entries)
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("interrupted copy wrote records: %+v", recs)
		}
	})

	t.Run("window opened then failure leaves and names copied files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-window-new-bad", "not json\n")
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Window output bad.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch failure")
		}
		assertContains(t, stderr, "cannot read rex window new output")
		assertContains(t, stderr, "prompt file kept on rpi at ")
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected kept copied files dir, got %v (err %v)", entries, err)
		}
		dir := filepath.Join(remoteStateRoot(rf), "files", entries[0].Name())
		assertContains(t, stderr, dir)
		if got := readFileString(t, filepath.Join(dir, "note.md")); got != "note\n" {
			t.Fatalf("kept note.md = %q", got)
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("failed launch wrote records: %+v", recs)
		}
	})

	t.Run("cleanup failure names copied files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.writeFixtureFile("rex-window-new-fail", "simulated rex failure\n")
		sshPath := filepath.Join(rf.binDir, "ssh")
		orig, err := os.ReadFile(sshPath)
		if err != nil {
			t.Fatal(err)
		}
		writeExe(t, sshPath, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *'refusing to delete unexpected path'*) exit 1 ;; esac\n%s",
			strings.TrimPrefix(string(orig), "#!/bin/sh\n")))
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		_, stderr, code := rf.runInDir(rf.workRepo, "Cleanup fail.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch failure")
		}
		pidFile := filepath.Join(rf.root, "unused")
		_ = pidFile
		assertContains(t, stderr, "cleanup failed")
		assertContains(t, stderr, "copied files")
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected leftover copied files dir after cleanup failure, got %v (err %v)", entries, err)
		}
		filesDir := filepath.Join(remoteStateRoot(rf), "files", entries[0].Name())
		assertContains(t, stderr, filesDir)
	})

	t.Run("file deleted after check still sends checked bytes", func(t *testing.T) {
		rf := newRemoteFixture(t)
		marker := filepath.Join(rf.root, "after-validation")
		gatePath := filepath.Join(rf.root, "validation-gate")
		releaseGate := newFIFOGate(t, gatePath)
		wrapRecado(t, rf.fixture, fmt.Sprintf(`
if [ "${1:-}" = "whoami" ] && [ ! -f %q ]; then
    : > %q
    read _ < %q || true
fi`, marker, marker, gatePath))
		file := writeAttachment(t, t.TempDir(), "note.md", "original bytes\n")

		cmd := exec.Command(binaryPath, "subagent", "launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		cmd.Dir = rf.workRepo
		cmd.Env = rf.buildEnv()
		cmd.Stdin = strings.NewReader("Checked then changed.\n")
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		proc := startCmd(t, cmd, releaseGate)

		waitForFile(t, marker)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		releaseGate()
		if err := proc.wait(); err != nil {
			t.Fatalf("launch failed after file disappeared post-check: %v; stderr:\n%s", err, stderr.String())
		}
		parseLaunchJSON(t, stdout.String())
		rec := rf.onlyRecord()
		if got := readFileString(t, filepath.Join(remoteFilesDir(rf, rec.Name), "note.md")); got != "original bytes\n" {
			t.Fatalf("remote copy = %q, want checked bytes", got)
		}
	})

	t.Run("lost connection during attachments dir preparation cleans leftover files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		sshPath := filepath.Join(rf.binDir, "ssh")
		orig, err := os.ReadFile(sshPath)
		if err != nil {
			t.Fatal(err)
		}
		origPath := filepath.Join(rf.binDir, "ssh.orig")
		writeExe(t, origPath, string(orig))
		writeExe(t, sshPath, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in\n  *'chmod 700 \"$dir\"'*)\n    %q \"$@\" >/dev/null 2>&1 || true\n    exit 1\n    ;;\nesac\nexec %q \"$@\"\n", origPath, origPath))
		_, stderr, code := rf.runInDir(rf.workRepo, "Lost during prepare.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch failure")
		}
		assertContains(t, stderr, "cannot prepare attachments directory")
		rf.assertNoBranchesOrWorktrees(t)
		rf.assertNoPromptFiles(t)
		entries, err := os.ReadDir(filepath.Join(remoteStateRoot(rf), "files"))
		if err == nil && len(entries) != 0 {
			t.Fatalf("failed preparation left files dirs: %v", entries)
		}
		if recs := rf.readRecords(); len(recs) != 0 {
			t.Fatalf("failed preparation wrote records: %+v", recs)
		}
	})

	t.Run("leftover files dir is replaced after checks pass", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "new.md", "new\n")
		filesRoot := filepath.Join(remoteStateRoot(rf), "files")
		wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *'chmod 700 "$files"'*)
    %s
    mkdir -p %q/"$name"
    printf 'old\n' > %q/"$name"/old.txt
    ;;
esac`, remoteSubagentNameShell, filesRoot, filesRoot))
		_, stderr, code := rf.runInDir(rf.workRepo, "Replace leftover.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code != 0 {
			t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
		}
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read files dir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "new.md" {
			t.Fatalf("files dir entries = %v, want only new.md", entries)
		}
		if got := readFileString(t, filepath.Join(dir, "new.md")); got != "new\n" {
			t.Fatalf("new.md = %q", got)
		}
	})

	t.Run("leftover files dir is kept when worktree checks refuse", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "new.md", "new\n")
		filesRoot := filepath.Join(remoteStateRoot(rf), "files")
		personal := filepath.Join(rf.remoteHome, "personal")
		wrapSSH(t, rf, fmt.Sprintf(`case "$*" in
  *wt-exists*)
    %s
    mkdir -p %q/"$name"
    printf 'old\n' > %q/"$name"/old.txt
    mkdir -p %q/"work-$name"
    printf 'occupied\n' > %q/"work-$name"/placeholder
    ;;
esac`, remoteSubagentNameShell, filesRoot, filesRoot, personal, personal))
		_, stderr, code := rf.runInDir(rf.workRepo, "Refuse leftover.\n",
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget", "--file", file)
		if code == 0 {
			t.Fatalf("expected launch refusal")
		}
		assertContains(t, stderr, "already exists")
		entries, err := os.ReadDir(filesRoot)
		if err != nil || len(entries) != 1 {
			t.Fatalf("leftover files dirs = %v, err=%v", entries, err)
		}
		dir := filepath.Join(filesRoot, entries[0].Name())
		if got := readFileString(t, filepath.Join(dir, "old.txt")); got != "old\n" {
			t.Fatalf("old.txt = %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "new.md")); !os.IsNotExist(err) {
			t.Fatalf("refused launch mixed in new.md (stat err=%v)", err)
		}
	})
}

func TestCloseRemoteDeletesCopiedFiles(t *testing.T) {
	t.Run("success deletes copied files with worktree branch and record", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		launchRemoteWithFiles(t, rf, "widget", file)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, stderr, "removed copied files "+dir+" on rpi")
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("close left copied files dir: stat err=%v", err)
		}
		if files := rf.stateFiles(); len(files) != 0 {
			t.Fatalf("close kept records: %v", files)
		}
	})

	t.Run("already missing worktree still deletes copied files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		launchRemoteWithFiles(t, rf, "widget", file)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		if err := os.RemoveAll(rec.CWD); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, stderr, "removed copied files "+dir+" on rpi")
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("close left copied files dir after missing worktree: stat err=%v", err)
		}
		if files := rf.stateFiles(); len(files) != 0 {
			t.Fatalf("close after missing worktree kept records: %v", files)
		}
	})

	t.Run("refused unfetched commit keeps files and retry deletes them", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		launchRemoteWithFiles(t, rf, "widget", file)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		commitRemoteFile(t, rf.remoteWorktree(rec.Name), "remote.txt", "remote work\n")

		_, stderr, code := rf.run("close", rec.Name)
		if code == 0 {
			t.Fatalf("expected close refusal")
		}
		assertContains(t, stderr, "not in the local repo")
		assertContains(t, stderr, "and record")
		if _, err := os.Stat(filepath.Join(dir, "note.md")); err != nil {
			t.Fatalf("refused close deleted copied files: %v", err)
		}
		if len(rf.stateFiles()) != 1 {
			t.Fatalf("refused close dropped record: %v", rf.stateFiles())
		}

		if _, stderr, code := rf.run("fetch", rec.Name); code != 0 {
			t.Fatalf("fetch exit = %d, stderr:\n%s", code, stderr)
		}
		_, stderr, code = rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close after fetch exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, stderr, "removed copied files "+dir+" on rpi")
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("close after fetch left copied files: stat err=%v", err)
		}
		if files := rf.stateFiles(); len(files) != 0 {
			t.Fatalf("close after fetch kept records: %v", files)
		}
	})

	t.Run("refused uncommitted change keeps files", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		launchRemoteWithFiles(t, rf, "widget", file)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		if err := os.WriteFile(filepath.Join(rec.CWD, "dirty.txt"), []byte("dirty\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code == 0 {
			t.Fatalf("expected close refusal")
		}
		assertContains(t, stderr, "uncommitted changes")
		if _, err := os.Stat(filepath.Join(dir, "note.md")); err != nil {
			t.Fatalf("refused close deleted copied files: %v", err)
		}
		if len(rf.stateFiles()) != 1 {
			t.Fatalf("refused close dropped record: %v", rf.stateFiles())
		}
	})

	t.Run("deletion failure keeps record and retry succeeds", func(t *testing.T) {
		rf := newRemoteFixture(t)
		file := writeAttachment(t, t.TempDir(), "note.md", "note\n")
		launchRemoteWithFiles(t, rf, "widget", file)
		rec := rf.onlyRecord()
		dir := remoteFilesDir(rf, rec.Name)
		failMarker := filepath.Join(rf.root, "fail-delete")
		if err := os.WriteFile(failMarker, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
		sshPath := filepath.Join(rf.binDir, "ssh")
		orig, err := os.ReadFile(sshPath)
		if err != nil {
			t.Fatal(err)
		}
		writeExe(t, sshPath, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *'refusing to delete unexpected path'*)\n  if [ -f %q ]; then exit 1; fi ;;\nesac\n%s",
			failMarker, strings.TrimPrefix(string(orig), "#!/bin/sh\n")))

		_, stderr, code := rf.run("close", rec.Name)
		if code == 0 {
			t.Fatalf("expected close failure")
		}
		assertContains(t, stderr, "could not delete copied files "+dir+" on rpi")
		assertContains(t, stderr, "kept record")
		if _, err := os.Stat(filepath.Join(dir, "note.md")); err != nil {
			t.Fatalf("delete failure removed copied files: %v", err)
		}
		if len(rf.stateFiles()) != 1 {
			t.Fatalf("delete failure dropped record: %v", rf.stateFiles())
		}

		if err := os.Remove(failMarker); err != nil {
			t.Fatal(err)
		}
		_, stderr, code = rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("retry close exit = %d, stderr:\n%s", code, stderr)
		}
		assertContains(t, stderr, "removed copied files "+dir+" on rpi")
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("retry close left copied files: stat err=%v", err)
		}
		if files := rf.stateFiles(); len(files) != 0 {
			t.Fatalf("retry close kept records: %v", files)
		}
	})

	t.Run("record written without files closes normally", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		if rec.RemoteFiles != "" {
			t.Fatalf("record without --file has remote_files %q", rec.RemoteFiles)
		}
		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit = %d, stderr:\n%s", code, stderr)
		}
		assertNotContains(t, stderr, "removed copied files")
		if files := rf.stateFiles(); len(files) != 0 {
			t.Fatalf("close kept records: %v", files)
		}
	})
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}
