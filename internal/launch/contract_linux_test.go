package launch_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/testenv"
)

// The runaways, each run by a /bin/sh of its own. On a refused fork bash
// retries for seconds and dash exits, so the test ends the first from outside;
// the trap keeps a dash in the scope, at its limit, until then.
const (
	endlessProcesses = `trap 'read -r _' EXIT
while :; do sleep 30 & done`
	endlessMemory = `x=x; while :; do x=$x$x; done`
)

// The limits of one scope against the real systemd user manager: a scope that
// runs away is contained and its neighbour still answers. The slice around
// both is capped, so the test is harmless when the scope limits do not hold.
func TestContractScopeLimits(t *testing.T) {
	if os.Getenv("CONTRACT_TESTS") != "1" {
		t.Skip("contract test against the real systemd; run scripts/check --contract (it sets CONTRACT_TESTS=1)")
	}
	systemd := userManager(t)

	// No dashes: systemd reads them as parent slices, which would stay behind.
	slice := fmt.Sprintf("recadocontract%dx%d.slice", os.Getpid(), time.Now().UnixNano())
	var scopes []*scope
	t.Cleanup(func() {
		for _, s := range scopes {
			_ = s.stdin.Close()
		}
		if out, err := systemd("systemctl", "stop", slice).CombinedOutput(); err != nil {
			t.Errorf("systemctl stop %s: %v: %s", slice, err, out)
		}
		for _, s := range scopes {
			_ = s.cmd.Wait()
		}
		if out, err := systemd("systemctl", "revert", slice).CombinedOutput(); err != nil {
			t.Errorf("systemctl revert %s: %v: %s", slice, err, out)
		}
	})
	out, err := systemd("systemctl", "set-property", "--runtime", slice,
		"TasksMax=100", "MemoryMax=256M", "MemorySwapMax=0").CombinedOutput()
	if err != nil {
		t.Fatalf("systemctl set-property %s: %v: %s", slice, err, out)
	}

	start := func(script string, args ...string) *scope {
		t.Helper()
		cmd := systemd("systemd-run", append([]string{"--scope", "--quiet", "--collect", "--slice=" + slice,
			"--property=TasksMax=20", "--property=MemoryMax=32M", "--property=OOMPolicy=continue",
			"--property=RuntimeMaxSec=30", "--", "/bin/sh", "-c",
			"read -r cgroup </proc/self/cgroup; echo \"cgroup ${cgroup#0::}\"\n" + script, "sh"}, args...)...)
		s := &scope{cmd: cmd}
		cmd.Stdout, cmd.Stderr = &s.out, &s.out
		if s.stdin, err = cmd.StdinPipe(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		scopes = append(scopes, s)
		s.expect(t, "\n")
		line, _, _ := strings.Cut(s.out.String(), "\n")
		path, ok := strings.CutPrefix(line, "cgroup ")
		if !ok {
			t.Fatalf("systemd-run --scope: want the shell to start, got %q", s.out.String())
		}
		s.cgroup = filepath.Join("/sys/fs/cgroup", path)
		return s
	}
	runaway := start(`while read -r order; do
	case $order in
	processes) /bin/sh -c "$1"; echo "processes ended $?" ;;
	memory) /bin/sh -c "$2"; echo "memory ended $?" ;;
	alive) echo "still alive" ;;
	esac
done`, endlessProcesses, endlessMemory)
	neighbour := start(`while read -r word; do /bin/echo "neighbour $word"; done`)

	// Nothing runs away unless the kernel holds the cap around both scopes.
	for _, s := range scopes {
		if got := filepath.Base(filepath.Dir(s.cgroup)); got != slice {
			t.Fatalf("scope cgroup %s: want it in %s", s.cgroup, slice)
		}
	}
	for file, want := range map[string]string{"pids.max": "100", "memory.max": "268435456", "memory.swap.max": "0"} {
		path := filepath.Join(filepath.Dir(runaway.cgroup), file)
		got, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Fatalf("slice cap %s: want %s, got %q, %v", path, want, got, err)
		}
	}
	answers := func(word string) {
		t.Helper()
		neighbour.send(t, word)
		neighbour.expect(t, "neighbour "+word+"\n")
	}

	runaway.send(t, "processes")
	// The shell's own words for the refused fork.
	runaway.expect(t, "fork")
	if n := runaway.events(t, "pids.events", "max"); n == 0 {
		t.Errorf("pids.events max = 0: the scope's task limit never refused a process")
	}
	answers("after-processes")
	runaway.killAllButShell(t)
	runaway.expect(t, "processes ended ")

	runaway.send(t, "memory")
	runaway.expect(t, "memory ended 137\n")
	// .local counts only the scope's own limit, not the slice's.
	if n := runaway.events(t, "memory.events.local", "max"); n == 0 {
		t.Errorf("memory.events.local max = 0: the scope's memory limit was never reached")
	}
	if n := runaway.events(t, "memory.events", "oom_kill"); n == 0 {
		t.Errorf("memory.events oom_kill = 0: the kernel killed nothing in the scope")
	}
	runaway.send(t, "alive")
	runaway.expect(t, "still alive\n")
	answers("after-memory")
}

// userManager returns a maker of systemd commands for the owner's user manager,
// each bounded in time, and skips the test when there is none. The tests run
// with a throwaway XDG_RUNTIME_DIR, so scripts/check passes the real one.
func userManager(t *testing.T) func(name string, args ...string) *exec.Cmd {
	t.Helper()
	runtimeDir := os.Getenv("CONTRACT_SYSTEMD_RUNTIME_DIR")
	if runtimeDir == "" {
		t.Skip("no systemd user manager: CONTRACT_SYSTEMD_RUNTIME_DIR is empty (scripts/check --contract sets it from XDG_RUNTIME_DIR)")
	}
	// A bus address would win over the runtime directory.
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=")
	})
	env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	command := func(name string, args ...string) *exec.Cmd {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, name, append([]string{"--user"}, args...)...)
		cmd.Env = env
		cmd.WaitDelay = time.Second
		return cmd
	}
	if out, err := command("systemctl", "show-environment").CombinedOutput(); err != nil {
		t.Skipf("no systemd user manager: systemctl --user show-environment: %v: %s", err, out)
	}
	return command
}

// scope is a shell in a systemd scope of its own, driven line by line.
type scope struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    scopeOutput
	cgroup string
}

func (s *scope) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(s.stdin, line+"\n"); err != nil {
		t.Fatalf("send %q to the scope: %v; output %q", line, err, s.out.String())
	}
}

func (s *scope) expect(t *testing.T, text string) {
	t.Helper()
	testenv.Eventually(t, fmt.Sprintf("want %q from the scope", text), func() (bool, string) {
		out := s.out.String()
		return strings.Contains(out, text), strconv.Quote(out)
	})
}

// killAllButShell kills what the scope's shell started, until only it is left.
// Again and again, as a runaway forks while its processes are being killed.
func (s *scope) killAllButShell(t *testing.T) {
	t.Helper()
	// systemd-run --scope execs the shell, so this is its pid.
	shell := strconv.Itoa(s.cmd.Process.Pid)
	testenv.Eventually(t, "want only the shell "+shell+" left in the scope", func() (bool, string) {
		data, err := os.ReadFile(filepath.Join(s.cgroup, "cgroup.procs"))
		if err != nil {
			return false, err.Error()
		}
		pids := strings.Fields(string(data))
		for _, pid := range pids {
			if n, err := strconv.Atoi(pid); err == nil && pid != shell {
				_ = syscall.Kill(n, syscall.SIGKILL)
			}
		}
		return slices.Equal(pids, []string{shell}), string(data)
	})
}

// events reads one counter of an events file in the scope's cgroup.
func (s *scope) events(t *testing.T, file, key string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.cgroup, file))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == key {
			n, err := strconv.Atoi(fields[1])
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("%s: no %s in %q", file, key, data)
	return 0
}

type scopeOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *scopeOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *scopeOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}
