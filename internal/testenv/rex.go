package testenv

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// RexServer is the setup of a contract test: it starts a private server of the
// rex on PATH, points every rex call of this process at it until the test ends,
// and stops it then. Without CONTRACT_TESTS=1 it skips the test.
//
// The server of the owner of the machine is out of reach: the environment names
// only the private one, and the rex that the test finds on PATH refuses to run
// with any other.
func RexServer(t *testing.T) {
	t.Helper()
	if os.Getenv("CONTRACT_TESTS") != "1" {
		t.Skip("contract test against the installed rex; run scripts/check --contract (it sets CONTRACT_TESTS=1)")
	}
	real, err := exec.LookPath("rex")
	if err == nil {
		real, err = filepath.Abs(real)
	}
	if err != nil {
		t.Fatalf("contract test: no rex on PATH: %v", err)
	}
	// Socket paths have a length limit, so not below TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "rc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	endpoint := "unix://" + filepath.Join(dir, "s.sock")
	config := filepath.Join(dir, "init.lua")
	guard := fmt.Sprintf(`#!/bin/sh
refuse() {
	echo "contract test: refusing a rex call that may not reach the private server" >&2
	exit 97
}
[ "${REX_SERVER:-}" = '%s' ] && [ "${REX_RUNTIME_DIR:-}" = '%s' ] || refuse
for arg; do
	case $arg in
	--) break ;;
	-S* | --server*) refuse ;;
	esac
done
exec '%s' "$@"
`, endpoint, dir, real)
	for path, file := range map[string]struct {
		body string
		mode os.FileMode
	}{config: {"", 0o600}, filepath.Join(dir, "bin", "rex"): {guard, 0o700}} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.body), file.mode); err != nil {
			t.Fatal(err)
		}
	}

	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "REX_") {
			t.Setenv(name, "") // restored when the test ends
			_ = os.Unsetenv(name)
		}
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "REX_RUNTIME_DIR"} {
		t.Setenv(name, dir)
	}
	t.Setenv("REX_SERVER", endpoint)
	t.Setenv("REX_AUTOSTART", "false")
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	startRexServer(t, dir, real, "server", "run", "--listen", endpoint,
		"--state-dir", dir, "--restore=false", "--config", config)

	Eventually(t, "rex whoami --json: want the private server to answer, naming "+endpoint, func() (bool, string) {
		out, err := exec.Command("rex", "--autostart=false", "whoami", "--json").CombinedOutput()
		log, _ := os.ReadFile(filepath.Join(dir, "server.log"))
		return err == nil && strings.Contains(string(out), `"`+endpoint+`"`), fmt.Sprintf("%v: %s\nserver log:\n%s", err, out, log)
	})
}

// startRexServer runs the server in a process group of its own, below a shell
// that ends the group when its standard input closes, so the server also stops
// when the test process dies without cleaning up. The whole group, because the
// rex on PATH may be a script that runs the server as a child.
func startRexServer(t *testing.T, dir, rex string, args ...string) {
	t.Helper()
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	// The trap keeps the shell alive through its own group's signal.
	const watch = `dir=$1; shift; trap : TERM; "$@" & read -r _; kill -TERM 0; wait; rm -rf "$dir"`
	cmd := exec.Command("/bin/sh", append([]string{"-c", watch, "sh", dir, rex}, args...)...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("contract test: rex server run: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		exited := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()
		// Signal 0 finds whether anything in the group is still there.
		group := -cmd.Process.Pid
		for deadline := time.Now().Add(10 * time.Second); syscall.Kill(group, 0) == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				_ = syscall.Kill(group, syscall.SIGKILL)
				t.Error("contract test: the private rex server did not stop within 10s and was killed")
				break
			}
		}
		<-exited
	})
}

// RexWindow makes a session labelled label on the private server, with one
// window running the shell command. It reads only what recado reads from the
// two calls.
func RexWindow(t *testing.T, label, command string) (session, window, block string) {
	t.Helper()
	call := func(into any, args ...string) {
		t.Helper()
		out, err := exec.Command("rex", append([]string{"--autostart=false"}, args...)...).Output()
		if err != nil {
			t.Fatalf("rex %s: %v", strings.Join(args, " "), err)
		}
		if err := json.Unmarshal(out, into); err != nil {
			t.Fatalf("rex %s: want JSON, got %q: %v", strings.Join(args, " "), out, err)
		}
	}
	var created struct {
		SessionID string `json:"session_id"`
	}
	call(&created, "new", label, "-c", "/tmp", "--json")
	if created.SessionID == "" {
		t.Fatalf("rex new %s --json: want a session_id", label)
	}
	var opened struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	call(&opened, "window", "new", "-s", created.SessionID, label, "-c", "/tmp",
		"--focus=false", "--keep-open", "--shell=none", "--json", "--", "sh", "-c", command)
	if opened.WindowID == "" || len(opened.BlockIDs) == 0 {
		t.Fatalf("rex window new -s %s --json: want window_id and block_ids", created.SessionID)
	}
	return created.SessionID, opened.WindowID, opened.BlockIDs[0]
}

// Eventually polls ok until it holds, and fails the test with what it wanted
// and the last thing ok saw when it does not hold within 5 seconds.
func Eventually(t *testing.T, want string, ok func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		done, saw := ok()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s\nlast seen: %s", want, saw)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
