package clipboard

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	led := &bytes.Buffer{}
	wait, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"}), Out: led}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if wait == nil {
		t.Fatal("wl-copy returned no wait function")
	}
	if err := wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "recado://local/worker" {
		t.Errorf("clipboard = %q, want the exact address without a newline", got)
	}
	if led.Len() != 0 {
		t.Errorf("native copy also wrote OSC 52: %q", led.String())
	}
}

func TestCopyLinuxWithoutWaylandFallsBackToOSC52(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "wl-copy-ran")
	writeStub(t, dir, "wl-copy", "#!/bin/sh\ntouch "+marker+"\n")
	t.Setenv("PATH", dir)
	var out bytes.Buffer
	wait, err := System{GOOS: "linux", Getenv: envMap(nil), Out: &out}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if wait != nil {
		t.Error("OSC 52 copy returned a wait function")
	}
	want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("recado://local/worker")) + "\x1b\\"
	if out.String() != want {
		t.Errorf("terminal output = %q, want %q", out.String(), want)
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
	wait, err := System{GOOS: "darwin", Getenv: envMap(nil)}.Copy("recado+upstream://inst-1/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if wait == nil {
		t.Fatal("pbcopy returned no wait function")
	}
	if err := wait(); err != nil {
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
			var out bytes.Buffer
			env := map[string]string{key: "present"}
			wait, err := System{GOOS: "linux", Getenv: envMap(env), Out: &out}.Copy("recado://local/worker")
			if err != nil {
				t.Fatalf("Copy: %v", err)
			}
			if wait != nil {
				t.Error("OSC 52 copy returned a wait function")
			}
			want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("recado://local/worker")) + "\x1b\\"
			if out.String() != want {
				t.Errorf("terminal output = %q, want %q", out.String(), want)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("ssh copy ran local wl-copy: %v", err)
			}
		})
	}
}

func TestCopyFallsBackToOSC52WithoutClipboardTool(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	wait, err := System{GOOS: "linux", Getenv: envMap(nil), Out: &out}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("OSC 52 fallback failed: %v", err)
	}
	if wait != nil {
		t.Error("OSC 52 copy returned a wait function")
	}
	if !strings.Contains(out.String(), base64.StdEncoding.EncodeToString([]byte("recado://local/worker"))) {
		t.Errorf("terminal output = %q, want the address in OSC 52", out.String())
	}
}

func TestCopyReportsClipboardCommandFailure(t *testing.T) {
	dir := t.TempDir()
	writeStub(t, dir, "wl-copy", "#!/bin/sh\n/bin/cat >/dev/null\nexit 1\n")
	t.Setenv("PATH", dir)
	wait, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy start: %v", err)
	}
	if wait == nil {
		t.Fatal("failing wl-copy returned no wait function")
	}
	if err := wait(); err == nil || !strings.Contains(err.Error(), "wl-copy") {
		t.Errorf("wait = %v, want an error naming wl-copy", err)
	}
}

func TestCopyReportsOSC52WriteFailure(t *testing.T) {
	fail := writerFunc(func([]byte) (int, error) { return 0, errors.New("closed") })
	_, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"SSH_CONNECTION": "x"}), Out: fail}.Copy("recado://local/worker")
	if err == nil || !strings.Contains(err.Error(), "OSC 52") {
		t.Errorf("Copy = %v, want an OSC 52 write error", err)
	}
}

func TestCopyDetachesClipboardProcessFromTheTerminal(t *testing.T) {
	dir := t.TempDir()
	check := filepath.Join(dir, "sessions")
	writeStub(t, dir, "wl-copy", `#!/bin/sh
{
  /bin/ps -o sid= -p $$
  /bin/ps -o sid= -p $PPID
} > `+check+`
/bin/cat >/dev/null
`)
	t.Setenv("PATH", dir)
	wait, err := System{GOOS: "linux", Getenv: envMap(map[string]string{"WAYLAND_DISPLAY": "wayland-0"})}.Copy("recado://local/worker")
	if err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	got, err := os.ReadFile(check)
	if err != nil {
		t.Fatal(err)
	}
	sessions := strings.Fields(string(got))
	if len(sessions) != 2 {
		t.Fatalf("sessions = %q, want child and parent session ids", got)
	}
	if sessions[0] == sessions[1] {
		t.Errorf("clipboard tool stayed in the TUI's session %q, want its own", sessions[0])
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
