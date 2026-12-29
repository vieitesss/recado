package testenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// Run is the whole TestMain of a package that needs no other setup: it runs
// the tests under Guard and returns the exit code.
func Run(m *testing.M) int {
	cleanup, err := Guard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "test guard:", err)
		return 1
	}
	defer cleanup()
	return m.Run()
}

// Guard keeps the tests of a package away from the owner's real setup: an empty
// throwaway home for them and their children, and the clipboard guard. Call it
// first in TestMain and call the returned cleanup after m.Run.
// A test binary that a guarded test runs again inherits the guard, and keeps
// what the test set for it.
func Guard() (func(), error) {
	if os.Getenv(guardedEnv) != "" {
		return func() {}, nil
	}
	dir, restoreHome, err := guardHome()
	if err != nil {
		return nil, err
	}
	restoreClipboard, err := guardClipboard(dir)
	if err != nil {
		restoreHome()
		return nil, err
	}
	return func() {
		restoreClipboard()
		restoreHome()
	}, nil
}

const guardedEnv = "RECADO_TEST_GUARDED"

// ownerVars name folders and files of the owner. Unset, they fall back to
// below HOME, or to nothing.
var ownerVars = []string{
	"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
	"RECADO_STATE_DIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CLAUDE_ENV_FILE",
	"CLAUDE_CODE_MESSAGING_SOCKET", "REX_BIN_DIR",
}

// guardHome also returns the throwaway folder, which holds the home.
func guardHome() (string, func(), error) {
	// Asked while HOME is still the owner's: the Go tools keep their caches
	// there, and a go on PATH may be a shim that only starts with it.
	toolchain, err := goToolchain()
	if err != nil {
		return "", nil, err
	}
	dir, remove, err := throwawayDir()
	if err != nil {
		return "", nil, err
	}
	old := map[string]*string{}
	restore := func() {
		for name, value := range old {
			if value == nil {
				_ = os.Unsetenv(name)
			} else {
				_ = os.Setenv(name, *value)
			}
		}
		remove()
	}
	set := func(name string, value *string) {
		if _, saved := old[name]; !saved {
			old[name] = nil
			if was, ok := os.LookupEnv(name); ok {
				old[name] = &was
			}
		}
		if value == nil {
			err = errors.Join(err, os.Unsetenv(name))
		} else {
			err = errors.Join(err, os.Setenv(name, *value))
		}
	}
	home, runtime := filepath.Join(dir, "home"), filepath.Join(dir, "run")
	for _, name := range ownerVars {
		set(name, nil)
	}
	set("HOME", &home)
	set("XDG_RUNTIME_DIR", &runtime)
	set(guardedEnv, &dir)
	for name, value := range toolchain {
		set(name, &value)
	}
	err = errors.Join(err, os.Mkdir(home, 0o700), os.Mkdir(runtime, 0o700))
	// With telemetry on, a go command leaves a child behind that writes into
	// the home while it is being removed. Linux and macOS config folders.
	for _, config := range []string{".config", "Library/Application Support"} {
		telemetry := filepath.Join(home, config, "go", "telemetry")
		err = errors.Join(err, os.MkdirAll(telemetry, 0o700),
			os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o600))
	}
	if err != nil {
		restore()
		return "", nil, err
	}
	return dir, restore, nil
}

// goToolchain is what keeps the go commands of a test on the owner's caches and
// installed toolchain: the variables to set. Without a go on PATH there is
// nothing to keep.
func goToolchain() (map[string]string, error) {
	if _, err := exec.LookPath("go"); err != nil {
		return nil, nil
	}
	out, err := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV", "GOROOT").Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	vars := map[string]string{}
	if err := json.Unmarshal(out, &vars); err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	// The go of the toolchain itself, ahead of any shim.
	vars["PATH"] = filepath.Join(vars["GOROOT"], "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	delete(vars, "GOROOT")
	return vars, nil
}

// throwawayDir makes a folder that goes when remove is called, and also when
// the test process dies before that, on a panic or a timeout: a shell removes
// it once its standard input closes.
func throwawayDir() (dir string, remove func(), err error) {
	dir, err = os.MkdirTemp("", "recado-home-")
	if err != nil {
		return "", nil, err
	}
	cmd := exec.Command("/bin/sh", "-c", `read -r _; rm -rf "$1"`, "sh", dir)
	// A group of its own, so an interrupt of the tests does not end it too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return dir, func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}, nil
}
