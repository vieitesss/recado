package main

import (
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// replaceWait bounds every wait of these tests.
const replaceWait = 15 * time.Second

// switchbed is one temporary state directory, the remote machine "rpi" its
// relay pulls from through a fake ssh, and the old and new recado binaries.
// Every process runs with a temporary HOME, state and config.
type switchbed struct {
	t              *testing.T
	oldBin, newBin string
	state          string
	local          *store.Store
	env            []string
}

func newSwitchbed(t *testing.T) *switchbed {
	t.Helper()
	dir := t.TempDir()
	built := filepath.Join(dir, "recado")
	if out, err := osExec.Command("go", "build", "-o", built, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	code, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	b := &switchbed{t: t, state: filepath.Join(dir, "state")}
	for _, path := range []*string{&b.oldBin, &b.newBin} {
		name := "old"
		if path == &b.newBin {
			name = "new"
		}
		*path = filepath.Join(dir, name, "recado")
		if err := os.MkdirAll(filepath.Dir(*path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(*path, code, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The "remote" recado is this build, run against its own state.
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) shift 2 ;;
    *) break ;;
  esac
done
shift 2
unset RECADO_STATE_DIR
export XDG_STATE_HOME=%q
exec %q "$@"
`, filepath.Join(dir, "remote"), built)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	b.env = append(hermeticEnv(),
		"PATH="+dir+":/usr/bin:/bin",
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_STATE_HOME="+filepath.Join(dir, "xdg-state"),
		"RECADO_STATE_DIR="+b.state,
		"RECADO_HARNESS=",
		"RECADO_PID="+strconv.Itoa(os.Getpid()),
		"RECADO_ADDR=manager",
	)
	if b.local, err = store.Open(b.state); err != nil {
		t.Fatal(err)
	}
	b.run(b.newBin, "machine", "add", "rpi", "ssh", "rpi")
	return b
}

func (b *switchbed) run(bin string, args ...string) string {
	b.t.Helper()
	cmd := osExec.Command(bin, args...)
	cmd.Env = b.env
	cmd.WaitDelay = replaceWait
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.t.Fatalf("recado %v: %v: %s", args, err, out)
	}
	return string(out)
}

// reply has the remote agent "worker" answer the local agent to.
func (b *switchbed) reply(to, body string) {
	b.t.Helper()
	host := hostname(b.t)
	cmd := osExec.Command("ssh", "rpi", "recado", "send", "recado+upstream://"+host+"/"+to, body)
	cmd.Path = filepath.Join(filepath.Dir(filepath.Dir(b.newBin)), "ssh")
	cmd.Env = append(slices.Clone(b.env), "RECADO_ADDR=worker")
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("remote reply %q: %v: %s", body, err, out)
	}
}

// enroll records a live local agent as a sender to machine, so that its relay
// keeps running.
func (b *switchbed) enroll(agent store.Agent) {
	b.t.Helper()
	agent.PID = os.Getpid()
	if err := b.local.Register(agent); err != nil {
		b.t.Fatal(err)
	}
	enrollRelay(b.t, b.local, "rpi", agent.ID)
}

func (b *switchbed) lockPath() string { return filepath.Join(b.state, "relay", "rpi.lock") }

// startRelay starts `bin relay rpi`, the command line every release has used,
// and stops it when the test ends.
func (b *switchbed) startRelay(bin string, args ...string) *osExec.Cmd {
	b.t.Helper()
	cmd := osExec.Command(bin, append([]string{"relay", "rpi"}, args...)...)
	cmd.Env = b.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	b.t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	})
	b.waitFor("the relay to take its lock", func() bool { return !relayLockFree(b.lockPath()) })
	return cmd
}

// forgetRecordedPID leaves the instance lock as a v0.8.0 relay does.
func (b *switchbed) forgetRecordedPID() {
	b.t.Helper()
	if err := os.Truncate(b.lockPath(), 0); err != nil {
		b.t.Fatal(err)
	}
}

// stopSetupRelays stops, when the test ends, the relay setup started in this
// state directory, if it runs the new binary.
func (b *switchbed) stopSetupRelays() {
	b.t.Cleanup(func() {
		pid := recordedPID(b.lockPath())
		if pid > 0 && strings.HasPrefix(commandLine(pid), b.newBin+" ") {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			b.waitFor("the new relay to stop", func() bool { return relayLockFree(b.lockPath()) })
		}
	})
}

// replacedRelay checks that the relay of this state directory is now another
// process running the new binary, and returns its PID.
func (b *switchbed) replacedRelay(old int) int {
	b.t.Helper()
	pid := recordedPID(b.lockPath())
	if pid <= 0 || pid == old {
		b.t.Fatalf("recorded relay PID = %d, want a new process (old %d)", pid, old)
	}
	if got := commandLine(pid); got != b.newBin+" relay rpi" {
		b.t.Fatalf("new relay runs %q, want %q", got, b.newBin+" relay rpi")
	}
	if relayLockFree(b.lockPath()) {
		b.t.Fatal("no relay holds the instance lock")
	}
	return pid
}

func (b *switchbed) bodies(agent string) []string {
	b.t.Helper()
	msgs, err := b.local.Messages(agent)
	if err != nil {
		b.t.Fatal(err)
	}
	var bodies []string
	for _, msg := range msgs {
		bodies = append(bodies, msg.Envelope.Body)
	}
	return bodies
}

func (b *switchbed) waitFor(what string, done func() bool) {
	b.t.Helper()
	deadline := time.Now().Add(replaceWait)
	for !done() {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(b.state, "relay", "rpi.log"))
			b.t.Fatalf("timed out waiting for %s; relay log: %s", what, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func recordedPID(lockPath string) int {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	pid, _ := strconv.Atoi(fields[0])
	return pid
}

// commandLine is how ps shows process pid, or empty once it has exited.
func commandLine(pid int) string {
	out, err := osExec.Command("ps", "-ww", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestSetupReplacesRelayWithoutRecordedPID(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	b.reply("manager", "before")
	b.waitFor("the reply before the switch", func() bool { return len(b.bodies("manager")) == 1 })
	b.forgetRecordedPID()

	out := b.run(b.newBin, "skill", "setup")

	b.replacedRelay(old.Process.Pid)
	if want := "Relay                replaced   rpi\n"; !strings.Contains(out, want) {
		t.Errorf("setup output lacks %q:\n%s", want, out)
	}
	if err := syscall.Kill(-old.Process.Pid, 0); err == nil {
		t.Error("the old relay, or a process it started, is still running")
	}
	b.reply("manager", "after")
	b.waitFor("the reply after the switch", func() bool { return len(b.bodies("manager")) == 2 })
}
