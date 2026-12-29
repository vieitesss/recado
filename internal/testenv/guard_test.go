package testenv

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// guarded names the variables through which a test could reach the owner's
// folders or compositor.
var guarded = []string{
	"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"RECADO_STATE_DIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CLAUDE_ENV_FILE", "WAYLAND_DISPLAY",
	"CLAUDE_CODE_MESSAGING_SOCKET", "REX_BIN_DIR",
}

func TestGuardGivesTestsAndTheirChildrenAThrowawayHome(t *testing.T) {
	owner := t.TempDir()
	// This test runs under the guard itself.
	t.Setenv(guardedEnv, "")
	for _, name := range guarded {
		t.Setenv(name, filepath.Join(owner, name))
	}
	goEnv := func() string {
		out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV").CombinedOutput()
		if err != nil {
			t.Fatalf("go env: %v: %s", err, out)
		}
		return string(out)
	}
	// The toolchain keeps what it had, whatever the variables above do to its
	// defaults.
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		t.Setenv(name, "")
	}
	before := goEnv()

	cleanup, err := Guard()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	out, err := exec.Command("sh", "-c", "env").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		name, value, _ := strings.Cut(line, "=")
		// The Go variables are meant to stay, checked below.
		if strings.Contains(value, owner) && name != "PATH" && !strings.HasPrefix(name, "GO") {
			t.Errorf("a child of a guarded test sees %s=%s, the owner's", name, value)
		}
	}
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME is empty, want a throwaway folder")
	}
	err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != "mode" {
			t.Errorf("the throwaway home holds %s, want it empty", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if after := goEnv(); after != before {
		t.Errorf("go env under the guard = %q, want %q", after, before)
	}

	cleanup()
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("throwaway home %s after cleanup: %v, want it gone", home, err)
	}
	if got, want := os.Getenv("HOME"), filepath.Join(owner, "HOME"); got != want {
		t.Errorf("HOME after cleanup = %q, want %q", got, want)
	}
}

func TestGuardLeavesAGuardedTestsChildWhatTheTestSet(t *testing.T) {
	// As in a test binary that a test started, after that test set a folder.
	state := t.TempDir()
	t.Setenv("RECADO_STATE_DIR", state)

	cleanup, err := Guard()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	if got := os.Getenv("RECADO_STATE_DIR"); got != state {
		t.Errorf("RECADO_STATE_DIR = %q, want %q, which the test set", got, state)
	}
}
