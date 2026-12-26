package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	osExec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// replaceWait bounds every wait of these tests.
const replaceWait = 15 * time.Second

var build struct {
	once sync.Once
	dir  string // removed by TestMain
	bin  string
	err  error
}

// builtRecado builds recado once for every test that asks, and returns its path.
func builtRecado(t *testing.T) string {
	t.Helper()
	build.once.Do(func() {
		if build.dir, build.err = os.MkdirTemp("", "recado-build"); build.err != nil {
			return
		}
		build.bin = filepath.Join(build.dir, "recado")
		build.err = buildTestRecado(build.bin)
	})
	if build.err != nil {
		t.Fatal(build.err)
	}
	return build.bin
}

// buildTestRecado builds recado with a longer Pi push timeout than the product's
// 2 s: these tests hold a push open while they do their own work, and on a slow
// machine that work takes longer than the timeout. The timeout itself is tested
// in the harness package.
func buildTestRecado(bin string) error {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return err
	}
	pi := filepath.Join(root, "internal", "harness", "pi.go")
	source, err := os.ReadFile(pi)
	if err != nil {
		return err
	}
	const want = "const piTimeout = 2 * time.Second"
	if !strings.Contains(string(source), want) {
		return fmt.Errorf("%s no longer has %q", pi, want)
	}
	changed := strings.Replace(string(source), want, "const piTimeout = time.Minute", 1)
	testPi := filepath.Join(filepath.Dir(bin), "pi.go")
	if err := os.WriteFile(testPi, []byte(changed), 0o600); err != nil {
		return err
	}
	overlay := filepath.Join(filepath.Dir(bin), "overlay.json")
	mapping, err := json.Marshal(map[string]map[string]string{"Replace": {pi: testPi}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(overlay, mapping, 0o600); err != nil {
		return err
	}
	if out, err := osExec.Command("go", "build", "-overlay", overlay, "-o", bin, ".").CombinedOutput(); err != nil {
		return fmt.Errorf("build: %v: %s", err, out)
	}
	return nil
}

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

// writeExecutable writes a binary or script the tests will execute. Holding
// ForkLock for reading keeps a parallel test's fork from inheriting the write
// descriptor until exec, which would make executing the file fail ETXTBSY.
func writeExecutable(path string, data []byte, mode os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func newSwitchbed(t *testing.T) *switchbed {
	t.Helper()
	dir := t.TempDir()
	built := builtRecado(t)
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
		if err := writeExecutable(*path, code, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The "remote" recado is this build, run against a state of its own for each
	// target.
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) shift 2 ;;
    *) break ;;
  esac
done
export XDG_STATE_HOME=%q-"$1"
shift 2
unset RECADO_STATE_DIR
exec %q "$@"
`, filepath.Join(dir, "remote"), built)
	if err := writeExecutable(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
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

// command is recado bin with args in this switchbed, not yet started.
func (b *switchbed) command(bin string, args ...string) *osExec.Cmd {
	cmd := osExec.Command(bin, args...)
	cmd.Env = b.env
	cmd.WaitDelay = replaceWait
	return cmd
}

func (b *switchbed) run(bin string, args ...string) string {
	b.t.Helper()
	out, err := b.command(bin, args...).CombinedOutput()
	if err != nil {
		b.t.Fatalf("recado %v: %v: %s", args, err, out)
	}
	return string(out)
}

// reply has the remote agent "worker" answer the local agent to.
func (b *switchbed) reply(to, body string) {
	b.t.Helper()
	b.replyFrom("rpi", to, body)
}

// replyFrom is reply from the "worker" of the ssh target.
func (b *switchbed) replyFrom(target, to, body string) {
	b.t.Helper()
	host := hostname(b.t)
	ssh := filepath.Join(filepath.Dir(b.state), "ssh")
	cmd := osExec.Command(ssh, target, "recado", "send", "recado+upstream://"+host+"/"+to, body)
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
func (b *switchbed) startRelay(bin string, inherited ...*os.File) *osExec.Cmd {
	b.t.Helper()
	cmd := osExec.Command(bin, "relay", "rpi")
	cmd.Env = b.env
	cmd.ExtraFiles = inherited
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
	// Until it has written its record, it would overwrite one a test plants.
	b.waitFor("the relay to take its lock and record itself", func() bool {
		return !relayLockFree(b.lockPath()) && recordedPID(b.lockPath()) == cmd.Process.Pid
	})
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
		if pid > 0 {
			got := commandLine(pid)
			if strings.HasPrefix(got, b.newBin+" ") || strings.HasPrefix(got, resolvedPath(b.newBin)+" ") {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				b.waitFor("the new relay to stop", func() bool { return relayLockFree(b.lockPath()) })
			}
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
	want := b.newBin + " relay rpi"
	if got := commandLine(pid); got != want && got != resolvedPath(b.newBin)+" relay rpi" {
		b.t.Fatalf("new relay runs %q, want %q", got, want)
	}
	if relayLockFree(b.lockPath()) {
		b.t.Fatal("no relay holds the instance lock")
	}
	return pid
}

// startSetup starts the new binary's `skill setup` and returns a function that
// waits for it to succeed and returns its output.
func (b *switchbed) startSetup() func() string {
	b.t.Helper()
	_, wait := b.startSetupProcess()
	return wait
}

// startSetupProcess is startSetup with the command, so a test can hold setup
// at a chosen step.
func (b *switchbed) startSetupProcess() (*osExec.Cmd, func() string) {
	b.t.Helper()
	cmd := osExec.Command(b.newBin, "skill", "setup")
	cmd.Env = b.env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	b.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, func() string {
		b.t.Helper()
		select {
		case err := <-done:
			if err != nil {
				b.t.Fatalf("setup: %v: %s", err, &out)
			}
		case <-time.After(2 * replaceWait):
			b.t.Fatal("setup did not end")
		}
		return out.String()
	}
}

// successor takes the instance lock as soon as the running Relay lets go of it,
// and hands it to a process that holds it as another Relay would. It returns
// that process's PID.
func (b *switchbed) successor() <-chan int {
	b.t.Helper()
	self, err := os.Executable()
	if err != nil {
		b.t.Fatal(err)
	}
	started := make(chan int, 1)
	stop := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		lock, err := store.LockFile(b.lockPath(), os.O_RDWR, syscall.LOCK_EX)
		if err != nil {
			b.t.Error(err)
			return
		}
		cmd := &osExec.Cmd{Path: self, Args: []string{self, "relay", "rpi"}, Env: append(b.env, actAsRelayEnv+"=1"), ExtraFiles: []*os.File{lock}}
		err = cmd.Start()
		_ = lock.Close() // the process keeps the lock
		if err != nil {
			b.t.Error(err)
			return
		}
		started <- cmd.Process.Pid
		<-stop
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	b.t.Cleanup(func() {
		close(stop)
		<-ended
	})
	return started
}

const actAsRelayEnv = "RECADO_TEST_ACT_AS_RELAY"

// actAsRelay records itself in the instance lock it was given as its first
// extra file, and holds it until killed.
func actAsRelay() {
	lock := os.NewFile(3, "instance lock")
	pid := os.Getpid()
	_ = lock.Truncate(0)
	_, _ = lock.WriteAt(fmt.Appendf(nil, "%d %s\n", pid, store.ProcessStartID(pid)), 0)
	time.Sleep(time.Minute)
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

func TestSetupReplacesRunningRelay(t *testing.T) {
	for name, recorded := range map[string]bool{"without a recorded PID": false, "with a recorded PID": true} {
		t.Run(name, func(t *testing.T) {
			b := newSwitchbed(t)
			b.enroll(store.Agent{ID: "manager"})
			old := b.startRelay(b.oldBin)
			b.stopSetupRelays()
			b.reply("manager", "before")
			b.waitFor("the reply before the switch", func() bool { return len(b.bodies("manager")) == 1 })
			if !recorded {
				b.forgetRecordedPID()
			} else if got := recordedPID(b.lockPath()); got != old.Process.Pid {
				t.Fatalf("recorded PID = %d, want the relay's %d", got, old.Process.Pid)
			}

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
		})
	}
}

// slowPi stands in for a Pi extension that is slow to take a message: while
// held, it acknowledges only when released. A push counts only if its sender is
// still there to be acknowledged.
type slowPi struct {
	t       *testing.T
	socket  string
	held    atomic.Bool
	dropped atomic.Bool   // the test kills the sender of the held push
	arrived chan struct{} // a push is waiting
	release chan struct{}

	mu     sync.Mutex
	pushed []string
}

func newSlowPi(t *testing.T) *slowPi {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "recado")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := &slowPi{t: t, socket: filepath.Join(dir, "pi.sock"), arrived: make(chan struct{}, 1), release: make(chan struct{})}
	ln, err := net.Listen("unix", p.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go p.take(conn)
		}
	}()
	return p
}

func (p *slowPi) take(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	held := p.held.CompareAndSwap(true, false)
	if held {
		p.arrived <- struct{}{}
		<-p.release
	}
	// A sender that is gone reads as closed, not as quiet.
	_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		if held && !p.dropped.Load() {
			p.t.Error("the held push was abandoned before it was released")
		}
		return
	}
	p.mu.Lock()
	p.pushed = append(p.pushed, line)
	p.mu.Unlock()
	_, _ = io.WriteString(conn, `{"ok":true}`+"\n")
}

// hold sends body to agent and returns once its push is waiting.
func (p *slowPi) hold(b *switchbed, agent, body string) {
	b.t.Helper()
	p.held.Store(true)
	b.reply(agent, body)
	select {
	case <-p.arrived:
	case <-time.After(replaceWait):
		b.t.Fatal("the relay did not push")
	}
}

// wasFrozen reports whether pid, a child of this test, has been stopped and
// continued since the last call.
func wasFrozen(pid int) bool {
	var status unix.WaitStatus
	got, err := unix.Wait4(pid, &status, unix.WCONTINUED|unix.WNOHANG, nil)
	return err == nil && got == pid && continuedStatus(status)
}

// continuedStatus reads a WCONTINUED wait status itself: x/sys's
// WaitStatus.Continued compares the signal with SIGSTOP, but macOS reports a
// continued child as stopped by SIGCONT (low 7 bits 0177, signal 0x13), while
// Linux reports the special value 0xffff.
func continuedStatus(status unix.WaitStatus) bool {
	const (
		stoppedBits    = 0x7f
		linuxContinued = 0xffff
		darwinSIGCONT  = 0x13
	)
	return status == linuxContinued ||
		(status&stoppedBits == stoppedBits && status>>8 == darwinSIGCONT)
}

// stoppedStatus reports whether status is a child stopped by SIGSTOP. Reading
// it from the raw wait status works on Linux and macOS, whose SIGSTOP signals
// differ.
func stoppedStatus(status unix.WaitStatus) bool {
	const stoppedBits = 0x7f
	return status&stoppedBits == stoppedBits && syscall.Signal(status>>8) == syscall.SIGSTOP
}

// waitStopped waits until pid has stopped.
func (b *switchbed) waitStopped(pid int) {
	b.t.Helper()
	b.waitFor("the setup process to stop", func() bool {
		var status unix.WaitStatus
		got, err := unix.Wait4(pid, &status, unix.WUNTRACED|unix.WNOHANG, nil)
		if err != nil {
			b.t.Fatal(err)
		}
		return got == pid && stoppedStatus(status)
	})
}

func TestContinuedStatusReadsDarwinAndLinuxValues(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status unix.WaitStatus
		want   bool
	}{
		{name: "macOS continued", status: 0x137f, want: true},
		{name: "Linux continued", status: 0xffff, want: true},
		{name: "stopped by SIGSTOP on macOS", status: 0x117f, want: false},
		{name: "stopped", status: 0x147f, want: false},
		{name: "exited", status: 0x0000, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := continuedStatus(tc.status); got != tc.want {
				t.Fatalf("continuedStatus(%#x) = %t, want %t", tc.status, got, tc.want)
			}
		})
	}
}

func TestStoppedStatusRecognizesSIGSTOPOnly(t *testing.T) {
	stopped := unix.WaitStatus(uint32(syscall.SIGSTOP)<<8 | 0x7f)
	if !stoppedStatus(stopped) {
		t.Errorf("stoppedStatus(SIGSTOP %#x) = false, want true", stopped)
	}
	for _, status := range []unix.WaitStatus{
		0xffff,
		unix.WaitStatus(uint32(syscall.SIGCONT)<<8 | 0x7f),
		0x0000,
	} {
		if stoppedStatus(status) {
			t.Errorf("stoppedStatus(%#x) = true, want false", status)
		}
	}
}

// pushes counts the messages with body that were pushed.
func (p *slowPi) pushes(body string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, line := range p.pushed {
		if strings.Contains(line, body) {
			n++
		}
	}
	return n
}

func TestSetupSwitchLosesNoReply(t *testing.T) {
	b := newSwitchbed(t)
	pi := newSlowPi(t)
	b.enroll(store.Agent{ID: "manager", Harness: "pi", Endpoint: pi.socket})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	b.forgetRecordedPID()
	b.reply("manager", "reply-before")
	b.waitFor("the reply before the switch", func() bool { return pi.pushes("reply-before") == 1 })

	pi.hold(b, "manager", "reply-pushing")
	// Sent now, the relay reads it only after the push it is inside.
	b.reply("manager", "reply-during")
	setup := b.startSetup()
	// Setup has to get to the relay and leave it, well within the push's limit.
	b.waitFor("setup to look at the relay", func() bool { return wasFrozen(old.Process.Pid) })
	time.Sleep(100 * time.Millisecond)
	if commandLine(old.Process.Pid) != b.oldBin+" relay rpi" {
		t.Error("the old relay was stopped in the middle of a push")
	}
	close(pi.release)
	setup()
	b.replacedRelay(old.Process.Pid)
	b.reply("manager", "reply-after")

	replies := []string{"reply-before", "reply-pushing", "reply-during", "reply-after"}
	b.waitFor("every reply", func() bool {
		return !slices.ContainsFunc(replies, func(body string) bool { return pi.pushes(body) == 0 })
	})
	got := b.bodies("manager")
	slices.Sort(got)
	want := slices.Sorted(slices.Values(replies))
	if !slices.Equal(got, want) {
		t.Errorf("mailbox = %q, want each reply once: %q", got, want)
	}
	for _, body := range replies {
		if n := pi.pushes(body); n != 1 {
			t.Errorf("%s pushed %d times, want once", body, n)
		}
	}
}

// decoy starts a process that is not a Relay and stops it when the test ends.
func decoy(t *testing.T) int {
	t.Helper()
	cmd := osExec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func (b *switchbed) record(pid int, start string) {
	b.t.Helper()
	if err := os.WriteFile(b.lockPath(), fmt.Appendf(nil, "%d %s\n", pid, start), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func TestSetupSignalsOnlyItsOwnRelay(t *testing.T) {
	b := newSwitchbed(t)
	// Another state directory's relay for a machine of the same name.
	other := newSwitchbed(t)
	other.enroll(store.Agent{ID: "manager"})
	theirs := other.startRelay(other.oldBin)
	sleeper := decoy(t)
	b.enroll(store.Agent{ID: "manager"})
	b.stopSetupRelays()

	// A stale record, naming first a PID since reused and then, as if the start
	// matched too, a relay that does not hold this lock.
	for _, stale := range []struct {
		pid   int
		start string
	}{
		{sleeper, "1"},
		{theirs.Process.Pid, store.ProcessStartID(theirs.Process.Pid)},
	} {
		old := b.startRelay(b.oldBin)
		b.record(stale.pid, stale.start)

		b.run(b.newBin, "skill", "setup")

		if got := commandLine(sleeper); got != "sleep 60" {
			t.Fatalf("the process with the reused PID runs %q", got)
		}
		if got := commandLine(theirs.Process.Pid); got != other.oldBin+" relay rpi" || relayLockFree(other.lockPath()) {
			t.Fatalf("the other state directory's relay runs %q", got)
		}
		fresh := b.replacedRelay(old.Process.Pid)
		_ = syscall.Kill(-fresh, syscall.SIGKILL)
		b.waitFor("the new relay to stop", func() bool { return relayLockFree(b.lockPath()) })
	}
}

func TestSetupStartsNoRelay(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	b.stopSetupRelays()
	// What a relay that has exited leaves, its PID since taken by another process.
	sleeper := decoy(t)
	if err := os.MkdirAll(filepath.Dir(b.lockPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	b.record(sleeper, store.ProcessStartID(sleeper))

	out := b.run(b.newBin, "skill", "setup")

	if strings.Contains(out, "Relay ") || strings.Contains(out, "warning") {
		t.Errorf("setup with no running relay said:\n%s", out)
	}
	if !relayLockFree(b.lockPath()) || recordedPID(b.lockPath()) != sleeper {
		t.Error("setup started a relay where none was running")
	}
	if got := commandLine(sleeper); got != "sleep 60" {
		t.Errorf("the process with the reused PID runs %q", got)
	}
}

func TestSetupWarnsOfRelayItCannotIdentify(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	// The lock of a machine listed before rpi, held by a process that is not a
	// relay, and recording another that is not either.
	stuck := filepath.Join(b.state, "relay", "aaa.lock")
	held, err := store.LockFile(stuck, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Unlock(held)
	sleeper := decoy(t)
	if _, err := fmt.Fprintf(held, "%d %s\n", sleeper, store.ProcessStartID(sleeper)); err != nil {
		t.Fatal(err)
	}

	out := b.run(b.newBin, "skill", "setup")

	for _, want := range []string{"warning: the aaa relay still runs the old binary", "kill the process that holds " + stuck} {
		if !strings.Contains(out, want) {
			t.Errorf("setup output lacks %q:\n%s", want, out)
		}
	}
	if got := commandLine(sleeper); got != "sleep 60" {
		t.Errorf("the recorded process runs %q", got)
	}
	b.replacedRelay(old.Process.Pid)
}

// Another process's delivery, to whatever agent, is not the relay's to finish.
func TestSetupDoesNotWaitForAnotherDelivery(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("known macOS limit: an open delivery lock counts as held (internal/relay/holder_darwin.go holdsAnyLock errs towards waiting), so a Relay waiting for a lock looks like it holds it")
	}
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	var releases []func()
	for _, agent := range []string{"manager", "bystander"} {
		release, err := b.local.LockDelivery(agent)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	// The Relay waits for one of them: it has not delivered anything yet.
	b.reply("manager", "held up")
	time.Sleep(300 * time.Millisecond)

	out := b.run(b.newBin, "skill", "setup")

	if strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}
	b.replacedRelay(old.Process.Pid)
	for _, release := range releases {
		release()
	}
	b.waitFor("the new relay to deliver", func() bool { return len(b.bodies("manager")) == 1 })
}

// A Relay whose Machine is gone from machines.toml could not be started again.
// `machine rm` ends it, so one is left when it could not, or when the file was
// edited by hand.
func TestSetupKeepsRelayOfRemovedMachine(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	machines := machine.Registry{Path: filepath.Join(filepath.Dir(b.state), "config", "recado", "machines.toml"), Kinds: machine.DefaultKinds()}
	if err := machines.Remove("rpi"); err != nil {
		t.Fatal(err)
	}

	out := b.run(b.newBin, "skill", "setup")

	for _, want := range []string{"warning: the rpi relay still runs the old binary", "kill the process that holds " + b.lockPath()} {
		if !strings.Contains(out, want) {
			t.Errorf("setup output lacks %q:\n%s", want, out)
		}
	}
	// No send to a Machine that is gone starts a Relay.
	if strings.Contains(out, "next send") {
		t.Errorf("setup output promises a new relay:\n%s", out)
	}
	if got := commandLine(old.Process.Pid); got != b.oldBin+" relay rpi" {
		t.Errorf("the old relay runs %q, want it left running", got)
	}
}

// Setup may leave a Relay on the old binary, so update's help cannot say that
// none is left.
func TestUpdateHelpSaysWhatSetupDoesToRelays(t *testing.T) {
	a, _ := newTestApp(t, false)
	for _, command := range [][]string{{"skill"}, {"update"}} {
		out, err := exec(t, a, "", append(command, "--help")...)
		if err != nil {
			t.Fatal(err)
		}
		help := strings.Join(strings.Fields(out), " ")
		for _, want := range []string{"restarts every running relay of this state directory", "A relay it cannot stop is left running", "ends every running Outbox follow"} {
			if !strings.Contains(help, want) {
				t.Errorf("%s help lacks %q:\n%s", strings.Join(command, " "), want, out)
			}
		}
	}
}

// relayMidPush starts a Relay and returns it inside a push that does not end by
// itself.
func (b *switchbed) relayMidPush() (*osExec.Cmd, *slowPi) {
	b.t.Helper()
	pi := newSlowPi(b.t)
	b.enroll(store.Agent{ID: "manager", Harness: "pi", Endpoint: pi.socket})
	cmd := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	pi.hold(b, "manager", "pushing")
	return cmd, pi
}

// exit kills the Relay under setup, as if it had ended by itself.
func (b *switchbed) exit(cmd *osExec.Cmd, pi *slowPi) {
	b.t.Helper()
	b.waitFor("setup to look at the relay", func() bool { return wasFrozen(cmd.Process.Pid) })
	b.kill(cmd, pi)
}

// kill ends the Relay's process group without waiting for setup to freeze it.
func (b *switchbed) kill(cmd *osExec.Cmd, pi *slowPi) {
	b.t.Helper()
	pi.dropped.Store(true)
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		b.t.Fatal(err)
	}
}

func TestSetupDoesNotRestartRelayThatExits(t *testing.T) {
	b := newSwitchbed(t)
	old, pi := b.relayMidPush()
	setup := b.startSetup()

	b.exit(old, pi)
	out := setup()

	if strings.Contains(out, "replaced") || strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}
	if !relayLockFree(b.lockPath()) {
		t.Errorf("a relay was started: %q", commandLine(recordedPID(b.lockPath())))
	}
}

// Two setups must not freeze one Relay: the SIGCONT of one could thaw it
// between the other's check and kill.
func TestSetupWaitsForAnotherSetupToLetGo(t *testing.T) {
	b := newSwitchbed(t)
	b.enroll(store.Agent{ID: "manager"})
	old := b.startRelay(b.oldBin)
	b.stopSetupRelays()
	// The hold another setup has while it is at a Relay.
	other, err := os.Open(filepath.Dir(b.lockPath()))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	setup := b.startSetup()
	// Left to itself, setup replaces an idle relay well within this.
	time.Sleep(time.Second)
	if wasFrozen(old.Process.Pid) || commandLine(old.Process.Pid) != b.oldBin+" relay rpi" {
		t.Error("setup froze a relay that another setup has hold of")
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	out := setup()

	b.replacedRelay(old.Process.Pid)
	if !strings.Contains(out, "replaced") || strings.Contains(out, "warning") {
		t.Errorf("setup output:\n%s", out)
	}
}

// Another Relay, started by another setup or by a send, may take over while
// setup is at work: the switch is then done.
func TestSetupLeavesSuccessorToRun(t *testing.T) {
	check := func(t *testing.T, b *switchbed, setup func() string, next <-chan int) {
		t.Helper()
		start := time.Now()
		out := setup()
		if took := time.Since(start); took > replaceWait {
			t.Errorf("setup took %s", took)
		}
		if !strings.Contains(out, "replaced") || strings.Contains(out, "warning") {
			t.Errorf("setup output:\n%s", out)
		}
		select {
		case pid := <-next:
			// Setup knows it by its command, maybe before it has recorded itself.
			b.waitFor("the successor to be the recorded relay", func() bool { return recordedPID(b.lockPath()) == pid })
		case <-time.After(replaceWait):
			t.Error("no successor took over")
		}
	}
	t.Run("once setup has stopped the old relay", func(t *testing.T) {
		b := newSwitchbed(t)
		b.enroll(store.Agent{ID: "manager"})
		b.startRelay(b.oldBin)
		b.stopSetupRelays()
		next := b.successor()
		check(t, b, b.startSetup(), next)
	})
	t.Run("after the old relay exits by itself", func(t *testing.T) {
		b := newSwitchbed(t)
		old, pi := b.relayMidPush()
		setupCmd, setup := b.startSetupProcess()
		b.waitFor("setup to look at the relay", func() bool { return wasFrozen(old.Process.Pid) })
		next := b.successor()
		// Hold setup between its polls while the old Relay exits, so the
		// successor takes the instance lock before setup can see it free.
		if err := syscall.Kill(setupCmd.Process.Pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		b.waitStopped(setupCmd.Process.Pid)
		t.Cleanup(func() { _ = syscall.Kill(setupCmd.Process.Pid, syscall.SIGCONT) })
		b.kill(old, pi)
		b.waitFor("the successor to hold the instance lock", func() bool {
			pid := recordedPID(b.lockPath())
			return pid != 0 && pid != old.Process.Pid && !relayLockFree(b.lockPath())
		})
		if err := syscall.Kill(setupCmd.Process.Pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		check(t, b, setup, next)
	})
}

// busy keeps the running Relay from being stopped, and returns how to let it go.
var busy = map[string]func(b *switchbed) (release func()){
	// The Relay's own push: it holds that delivery lock.
	"a push that does not end": func(b *switchbed) func() {
		pi := newSlowPi(b.t)
		b.enroll(store.Agent{ID: "manager", Harness: "pi", Endpoint: pi.socket})
		pi.hold(b, "manager", "pushing")
		return func() { close(pi.release) }
	},
	// The Relay has to be frozen to see this one, and then let go again.
	"an undeliverable notice being sent": func(b *switchbed) func() {
		env, err := envelope.New(addr.Local("worker"), addr.Local("ghost"), envelope.KindMessage, "hi", nil)
		if err != nil {
			b.t.Fatal(err)
		}
		base := strings.TrimSuffix(b.lockPath(), ".lock")
		for path, value := range map[string]any{
			base + ".undeliverable-state": map[string]time.Time{env.ID: time.Now().Add(-time.Hour)},
			base + ".undeliverable":       map[string]any{"envelope": env},
		} {
			data, err := json.Marshal(value)
			if err != nil {
				b.t.Fatal(err)
			}
			if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
				b.t.Fatal(err)
			}
		}
		return func() {}
	},
}

func TestSetupLeavesRelayThatWillNotStop(t *testing.T) {
	for name, keep := range busy {
		t.Run(name, func(t *testing.T) {
			b := newSwitchbed(t)
			b.enroll(store.Agent{ID: "manager"})
			old := b.startRelay(b.oldBin)
			b.stopSetupRelays()
			release := keep(b)
			// In process, to set a short limit.
			t.Setenv("HOME", t.TempDir())
			a, _ := newTestApp(t, false)
			a.Root = b.state
			a.Machines = &machine.Registry{Path: filepath.Join(filepath.Dir(b.state), "config", "recado", "machines.toml"), Kinds: machine.DefaultKinds()}
			a.stopWait = 500 * time.Millisecond

			start := time.Now()
			out, err := exec(t, a, "", "skill", "setup")

			if err != nil {
				t.Fatalf("setup failed: %v: %s", err, out)
			}
			if took := time.Since(start); took > replaceWait {
				t.Errorf("setup took %s", took)
			}
			for _, want := range []string{"warning: the rpi relay still runs the old binary", "rerun recado skill setup once it ends", "kill the process that holds " + b.lockPath()} {
				if !strings.Contains(out, want) {
					t.Errorf("setup output lacks %q:\n%s", want, out)
				}
			}
			// A push shows only in a frozen Relay; a notice in its files, so it
			// is left alone for however long the other machine takes.
			if frozen := wasFrozen(old.Process.Pid); frozen != (name == "a push that does not end") {
				t.Errorf("relay frozen = %v", frozen)
			}
			if got := commandLine(old.Process.Pid); got != b.oldBin+" relay rpi" {
				t.Fatalf("the relay runs %q", got)
			}
			release()
			// Left frozen, it would deliver nothing.
			b.reply("manager", "later")
			b.waitFor("the old relay to deliver", func() bool { return slices.Contains(b.bodies("manager"), "later") })
		})
	}
}
