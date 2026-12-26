package launch_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func wrapRexForLockTest(t *testing.T, f *fixture, body string) {
	t.Helper()
	path := filepath.Join(f.binDir, "rex")
	orig := path + ".orig"
	if err := os.Rename(path, orig); err != nil {
		t.Fatalf("rename rex stub: %v", err)
	}
	writeExe(t, path, "#!/bin/sh\nset -u\n"+body+"\nexec \""+orig+"\" \"$@\"\n")
}

func waitForMarkerOrDone(t *testing.T, done <-chan runResult, marker, label string) {
	t.Helper()
	deadline := time.Now().Add(testWaitTimeout)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		select {
		case res := <-done:
			t.Fatalf("%s exited before reaching %s: exit %d; stdout:\n%s stderr:\n%s", label, marker, res.code, res.stdout, res.stderr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not reach %s", label, marker)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitLaunchResult(t *testing.T, done <-chan runResult, label string) runResult {
	t.Helper()
	select {
	case res := <-done:
		return res
	case <-time.After(testWaitTimeout):
		t.Fatalf("%s did not finish", label)
		return runResult{}
	}
}

func TestLaunchLockBoundsRemoteWork(t *testing.T) {
	t.Parallel()

	t.Run("ssh call names the host and gives up", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.setEnv("SUBAGENT_LOCK_HOLD_MS", "8000")
		rf.setEnv("SUBAGENT_WINDOW_EXISTS_MS", "1000")
		marker := filepath.Join(rf.root, "ssh-prompt-started")
		gatePath := filepath.Join(rf.root, "ssh-prompt-gate")
		newFIFOGate(t, gatePath)
		wrapSSH(t, rf, fmt.Sprintf(`
case "$*" in
  *subagent-prompt.XXXXXX*)
    : > %q
    read _ < %q || true
    exit 1
    ;;
esac`, marker, gatePath))

		done := startLaunchAsync(t, rf.fixture, rf.workRepo, "Build the remote widget.\n", nil,
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		waitForMarkerOrDone(t, done, marker, "remote WritePrompt ssh")
		res := waitLaunchResult(t, done, "remote launch with hung ssh")
		if res.code == 0 {
			t.Fatalf("launch succeeded despite hung ssh; stdout:\n%s", res.stdout)
		}
		assertContains(t, res.stderr, "rpi")
		assertContains(t, res.stderr, "did not answer")
	})

	t.Run("rex -S session creation names the host and gives up", func(t *testing.T) {
		rf := newRemoteFixture(t)
		rf.setEnv("SUBAGENT_LOCK_HOLD_MS", "8000")
		rf.setEnv("SUBAGENT_WINDOW_EXISTS_MS", "1000")
		marker := filepath.Join(rf.root, "rex-new-started")
		gatePath := filepath.Join(rf.root, "rex-new-gate")
		newFIFOGate(t, gatePath)
		wrapRexForLockTest(t, rf.fixture, fmt.Sprintf(`
case "$*" in
  *" new subagents "*)
    : > %q
    read _ < %q || true
    exit 1
    ;;
esac`, marker, gatePath))

		done := startLaunchAsync(t, rf.fixture, rf.workRepo, "Build the remote widget.\n", nil,
			"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
		waitForMarkerOrDone(t, done, marker, "remote rex new")
		res := waitLaunchResult(t, done, "remote launch with hung rex new")
		if res.code == 0 {
			t.Fatalf("launch succeeded despite hung rex -S; stdout:\n%s", res.stdout)
		}
		assertContains(t, res.stderr, "rpi")
		assertContains(t, res.stderr, "did not answer")
	})

	t.Run("windowExistsAfterFailure still queries and counts in the hold", func(t *testing.T) {
		f := newFixture(t)
		f.setEnv("SUBAGENT_LOCK_HOLD_MS", "9000")
		f.setEnv("SUBAGENT_WINDOW_EXISTS_MS", "4000")
		newMarker := filepath.Join(f.root, "rex-window-new-started")
		lsMarker := filepath.Join(f.root, "rex-window-ls-started")
		newGatePath := filepath.Join(f.root, "rex-window-new-gate")
		lsGatePath := filepath.Join(f.root, "rex-window-ls-gate")
		newFIFOGate(t, newGatePath)
		newFIFOGate(t, lsGatePath)
		wrapRexForLockTest(t, f, fmt.Sprintf(`
case "$*" in
  *" window new "*)
    : > %q
    read _ < %q || true
    exit 1
    ;;
  *" window ls "*)
    : > %q
    read _ < %q || true
    exit 1
    ;;
esac`, newMarker, newGatePath, lsMarker, lsGatePath))

		done := f.runWithStdinAsync("Build the widget.\n",
			"launch", "--host", "local", "--stage", "build", "--item", "widget")
		waitForMarkerOrDone(t, done, newMarker, "rex window new")
		res := waitLaunchResult(t, done, "launch with hung window new and window ls")
		if res.code == 0 {
			t.Fatalf("launch succeeded despite hung rex; stdout:\n%s", res.stdout)
		}
		assertContains(t, res.stderr, "local")
		assertContains(t, res.stderr, "did not answer")
		assertContains(t, res.stderr, "cannot confirm with Rex that window")
		if _, err := os.Stat(lsMarker); err != nil {
			t.Fatalf("windowExistsAfterFailure did not call rex window ls: %v", err)
		}
		if strings.Contains(res.stderr, "another launch has held") {
			t.Fatalf("holder waited for the launch lock timeout instead of bounding its work:\n%s", res.stderr)
		}
	})
}

func TestLaunchLockReleasedBeforeRemotePromptCleanup(t *testing.T) {
	rf := newRemoteFixture(t)
	rf.writeFixtureFile("rex-window-new-fail", "Error: cannot open window\n")
	marker := filepath.Join(rf.root, "ssh-rm-started")
	gatePath := filepath.Join(rf.root, "ssh-rm-gate")
	releaseGate := newFIFOGate(t, gatePath)
	defer releaseGate()
	wrapSSH(t, rf, fmt.Sprintf(`
case "$*" in
  *subagent-prompt.*"rm -f "*)
    : > %q
    read _ < %q || true
    exit 1
    ;;
esac`, marker, gatePath))

	done := startLaunchAsync(t, rf.fixture, rf.workRepo, "Build the remote widget.\n", nil,
		"launch", "--host", "rpi", "--stage", "build", "--item", "widget")
	waitForMarkerOrDone(t, done, marker, "remote prompt cleanup ssh")

	lockPath := filepath.Join(rf.stateDir, "subagent", "launch.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open launch lock: %v", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		t.Fatalf("launch still holds launch.lock while remote prompt cleanup ssh is blocked: %v", err)
	}
	_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	_ = lockFile.Close()

	releaseGate()
	res := waitLaunchResult(t, done, "remote launch after prompt cleanup")
	if res.code == 0 {
		t.Fatalf("launch succeeded despite rex window new failure; stdout:\n%s", res.stdout)
	}
	assertContains(t, res.stderr, "cannot open window")
}
