package clipboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup, err := testenv.GuardClipboard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "clipboard test guard:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func writeStub(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func envMap(m map[string]string) func(string) string {
	return func(name string) string { return m[name] }
}

func TestCopyUsesWLCopyOnLinuxWayland(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "clip")
	stub := "#!/bin/sh\n/bin/cat > " + out + "\n"
	writeStub(t, dir, "wl-copy", stub)
	t.Setenv("PATH", dir)
	delivery, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if delivery.OSC52 {
		t.Error("native copy asked for OSC 52")
	}
	if delivery.Wait == nil {
		t.Fatal("wl-copy returned no wait function")
	}
	if err := delivery.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "recado://local/worker" {
		t.Errorf("clipboard = %q, want the exact address without a newline", got)
	}
}

func TestCopyLinuxWithoutWaylandFallsBackToOSC52(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "wl-copy-ran")
	writeStub(t, dir, "wl-copy", "#!/bin/sh\ntouch "+marker+"\n")
	t.Setenv("PATH", dir)
	delivery, err := System{GOOS: "linux", Getenv: envMap(nil)}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if !delivery.OSC52 {
		t.Error("Linux without WAYLAND_DISPLAY did not choose OSC 52")
	}
	if delivery.Wait != nil {
		t.Error("OSC 52 copy returned a wait function")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("Linux without WAYLAND_DISPLAY ran wl-copy: %v", err)
	}
}

func TestCopyUsesPbcopyOnMacOS(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "clip")
	writeStub(t, dir, "pbcopy", "#!/bin/sh\n/bin/cat > "+out+"\n")
	t.Setenv("PATH", dir)
	delivery, err := System{GOOS: "darwin", Getenv: envMap(nil)}.Copy("recado+upstream://inst-1/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if delivery.OSC52 {
		t.Error("macOS copy asked for OSC 52")
	}
	if delivery.Wait == nil {
		t.Fatal("pbcopy returned no wait function")
	}
	if err := delivery.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "recado+upstream://inst-1/worker" {
		t.Errorf("clipboard = %q, want the exact upstream address", got)
	}
}

func TestCopyOverSSHWithOSC52(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "wl-copy-ran")
	writeStub(t, dir, "wl-copy", "#!/bin/sh\ntouch "+marker+"\n")
	t.Setenv("PATH", dir)
	for _, key := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Run(key, func(t *testing.T) {
			env := map[string]string{"WAYLAND_DISPLAY": "wayland-0", key: "present"}
			delivery, err := System{GOOS: "linux", Getenv: envMap(env)}.Copy("recado://local/worker")
			if err != nil {
				t.Fatalf("Copy: %v", err)
			}
			if !delivery.OSC52 {
				t.Error("SSH copy did not choose OSC 52")
			}
			if delivery.Wait != nil {
				t.Error("OSC 52 copy returned a wait function")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("ssh copy ran local wl-copy: %v", err)
			}
		})
	}
}

func TestCopyFallsBackToOSC52WithoutClipboardTool(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	delivery, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("OSC 52 fallback failed: %v", err)
	}
	if !delivery.OSC52 {
		t.Error("missing wl-copy did not choose OSC 52")
	}
	if delivery.Wait != nil {
		t.Error("OSC 52 copy returned a wait function")
	}
}

func TestCopyReportsClipboardCommandFailure(t *testing.T) {
	dir := t.TempDir()
	writeStub(t, dir, "wl-copy", "#!/bin/sh\n/bin/cat >/dev/null\nexit 1\n")
	t.Setenv("PATH", dir)
	delivery, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy start: %v", err)
	}
	if delivery.Wait == nil {
		t.Fatal("failing wl-copy returned no wait function")
	}
	if err := delivery.Wait(); err == nil || !strings.Contains(err.Error(), "wl-copy") {
		t.Errorf("wait = %v, want an error naming wl-copy", err)
	}
}

func waitForPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				pid, err := strconv.Atoi(s)
				if err != nil {
					t.Fatalf("parse clipboard pid %q: %v", s, err)
				}
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pid in %s (last error: %v)", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCopyDetachesClipboardProcessFromTheTerminal(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	writeStub(t, dir, "wl-copy", "#!/bin/sh\necho $$ > "+pidFile+"\nexec /bin/sleep 30\n")
	t.Setenv("PATH", dir)
	delivery, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	pid := waitForPidFile(t, pidFile)
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	childSession, err := unix.Getsid(pid)
	if err != nil {
		t.Fatalf("clipboard session: %v", err)
	}
	parentSession, err := unix.Getsid(os.Getpid())
	if err != nil {
		t.Fatalf("test session: %v", err)
	}
	if childSession != pid {
		t.Errorf("clipboard tool session = %d, want its own session %d", childSession, pid)
	}
	if childSession == parentSession {
		t.Errorf("clipboard tool stayed in the TUI's session %d, want its own", childSession)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("stop clipboard tool: %v", err)
	}
	_ = delivery.Wait()
}
