package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

const listenerWait = 20 * time.Second

var listenerPortCounter atomic.Int64

// listenerLoopbackAddr returns a free loopback address that is never port 17236.
func listenerLoopbackAddr(t *testing.T) string {
	t.Helper()
	for i := range 2000 {
		n := int(listenerPortCounter.Add(1)) + os.Getpid()*31 + i*7919
		port := 20000 + n%30000
		if port == machine.DefaultPeerPort {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		return addr
	}
	t.Fatal("no free loopback port")
	return ""
}

type listenerNode struct {
	t            *testing.T
	name, id     string
	listen       string
	dir          string
	state        string
	configDir    string
	machinesPath string
	reg          *machine.Registry
	key          *peer.Key
}

func newListenerNode(t *testing.T, name, id, listen string) *listenerNode {
	t.Helper()
	dir := t.TempDir()
	configDir := filepath.Join(dir, "config")
	machinesPath := filepath.Join(configDir, "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(machinesPath), 0o700); err != nil {
		t.Fatal(err)
	}
	self := fmt.Sprintf("[self]\nid = %q\n", id)
	if listen != "" {
		self += fmt.Sprintf("listen = %q\n", listen)
	}
	if err := os.WriteFile(machinesPath, []byte(self), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := peer.Load(machinesPath)
	if err != nil {
		t.Fatal(err)
	}
	return &listenerNode{
		t:            t,
		name:         name,
		id:           id,
		listen:       listen,
		dir:          dir,
		state:        filepath.Join(dir, "state"),
		configDir:    configDir,
		machinesPath: machinesPath,
		reg:          &machine.Registry{Path: machinesPath, Kinds: machine.DefaultKinds()},
		key:          key,
	}
}

func (n *listenerNode) pin(other *listenerNode) {
	n.t.Helper()
	if err := n.reg.SetPeer(machine.Peer{
		Name:    other.name,
		ID:      other.id,
		Address: other.listen,
		Key:     other.key.Fingerprint(),
	}); err != nil {
		n.t.Fatal(err)
	}
}

func (n *listenerNode) listenerDir() string { return filepath.Join(n.state, "peer-listener") }
func (n *listenerNode) lockPath() string    { return filepath.Join(n.listenerDir(), "listener.lock") }
func (n *listenerNode) logPath() string     { return filepath.Join(n.listenerDir(), "listener.log") }
func (n *listenerNode) busyPath() string    { return filepath.Join(n.listenerDir(), "listener.busy") }

type listenerBed struct {
	t    *testing.T
	node *listenerNode
	bin  string
	env  []string
	st   *store.Store
}

func listenerEnv(dir, configDir, state string) []string {
	return envWith(hermeticEnv(), map[string]string{
		"HOME":             filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME":  configDir,
		"XDG_STATE_HOME":   filepath.Join(dir, "xdg-state"),
		"RECADO_STATE_DIR": state,
		"RECADO_HARNESS":   "",
		"RECADO_ADDR":      "",
		"RECADO_PID":       "",
	})
}

func newListenerBed(t *testing.T, node *listenerNode) *listenerBed {
	t.Helper()
	st, err := store.Open(node.state)
	if err != nil {
		t.Fatal(err)
	}
	return &listenerBed{
		t:    t,
		node: node,
		bin:  builtRecado(t),
		env:  listenerEnv(node.dir, node.configDir, node.state),
		st:   st,
	}
}

func (b *listenerBed) register(id string, pid int) {
	b.t.Helper()
	if err := b.st.Register(store.Agent{
		ID:      id,
		Harness: "fake",
		Name:    id,
		CWD:     "/work/" + id,
		PID:     pid,
		Started: time.Now().UTC(),
	}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *listenerBed) command(bin string, args ...string) *osExec.Cmd {
	cmd := osExec.Command(bin, args...)
	cmd.Env = b.env
	cmd.WaitDelay = listenerWait
	return cmd
}

func (b *listenerBed) run(bin string, args ...string) string {
	b.t.Helper()
	out, err := b.command(bin, args...).CombinedOutput()
	if err != nil {
		b.t.Fatalf("recado %v: %v: %s", args, err, out)
	}
	return string(out)
}

func (b *listenerBed) copyBinary(name string) string {
	b.t.Helper()
	data, err := os.ReadFile(b.bin)
	if err != nil {
		b.t.Fatal(err)
	}
	path := filepath.Join(b.node.dir, name, "recado")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		b.t.Fatal(err)
	}
	if err := writeExecutable(path, data, 0o700); err != nil {
		b.t.Fatal(err)
	}
	return path
}

type runningListener struct {
	cmd     *osExec.Cmd
	done    chan struct{}
	err     error
	out     bytes.Buffer
	started bool
}

func (b *listenerBed) startListener(bin string) *runningListener {
	b.t.Helper()
	p := &runningListener{cmd: b.command(bin, "peer-listener")}
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := p.cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	p.started = true
	p.done = make(chan struct{})
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	b.t.Cleanup(func() {
		if p.started {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
		}
	})
	return p
}

func (p *runningListener) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (b *listenerBed) waitRunning(p *runningListener) int {
	b.t.Helper()
	waitListenerFor(b.t, "the listener to take its lock and record itself", func() bool {
		pid := recordedPID(b.node.lockPath())
		return pid == p.cmd.Process.Pid
	})
	return p.cmd.Process.Pid
}

func syncKill(pid int, sig syscall.Signal) bool {
	return syscall.Kill(pid, sig) == nil
}

func (b *listenerBed) waitListening(addr string) {
	b.t.Helper()
	waitListenerFor(b.t, "the listener to open "+addr, func() bool {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
}

func (b *listenerBed) waitClosed(addr string) {
	b.t.Helper()
	waitListenerFor(b.t, "the listener to close "+addr, func() bool {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return true
		}
		_ = conn.Close()
		return false
	})
}

func (b *listenerBed) waitLog(part string) {
	b.t.Helper()
	waitListenerFor(b.t, "the log to contain "+strconv.Quote(part), func() bool {
		data, err := os.ReadFile(b.node.logPath())
		return err == nil && strings.Contains(string(data), part)
	})
}

func waitListenerFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(listenerWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b *listenerBed) send(from, to *listenerNode, toAgent, body string, timeout time.Duration) peer.Result {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	env, err := envelope.New(addr.Local("sender-agent"), addr.Local(toAgent), envelope.KindMessage, body, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	client := &peer.Client{Key: from.key, SelfID: from.id}
	return client.Send(ctx, machine.Peer{
		Name:    to.name,
		ID:      to.id,
		Address: to.listen,
		Key:     to.key.Fingerprint(),
	}, env)
}

type childProcess struct {
	cmd  *osExec.Cmd
	done chan struct{}
	once sync.Once
}

func startChild(t *testing.T) *childProcess {
	t.Helper()
	cmd := osExec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &childProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(c.stop)
	return c
}

func (c *childProcess) stop() {
	c.once.Do(func() {
		_ = c.cmd.Process.Kill()
		<-c.done
	})
}

func (b *listenerBed) stopRecordedListener() {
	b.t.Cleanup(func() {
		pid := recordedPID(b.node.lockPath())
		if pid <= 1 {
			return
		}
		if strings.Contains(commandLine(pid), " peer-listener") {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func TestPeerListenerStoresAMessageSentWithPeerClient(t *testing.T) {
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender.pin(receiver)
	receiver.pin(sender)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	body := "a body that must never reach the listener log"
	res := bed.send(sender, receiver, "worker", body, listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send = %+v, want Stored", res)
	}
	msgs, err := bed.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != body {
		t.Fatalf("worker mailbox = %+v, want one message with the body", msgs)
	}
	log, err := os.ReadFile(receiver.logPath())
	if err != nil {
		t.Fatal(err)
	}
	keyData, err := os.ReadFile(peer.KeyPath(sender.machinesPath))
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{
		"message body": body,
		"private key":  string(keyData),
		"fingerprint":  sender.key.Fingerprint(),
	} {
		if strings.Contains(string(log), secret) {
			t.Errorf("listener log holds the %s:\n%s", name, log)
		}
	}
}

func TestPeerListenerLogStaysBounded(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	bed := newListenerBed(t, node)
	bed.register("worker", os.Getpid())
	if err := os.MkdirAll(node.listenerDir(), store.DirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node.logPath(), bytes.Repeat([]byte("old line\n"), 200000), store.FileMode); err != nil {
		t.Fatal(err)
	}
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(node.listen)

	info, err := os.Stat(node.logPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 1<<20 {
		t.Errorf("listener log is %d bytes, want at most %d", info.Size(), 1<<20)
	}
}

func TestPeerListenerClosesPortWhenLastAgentEnds(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	bed := newListenerBed(t, node)
	child := startChild(t)
	bed.register("worker", child.cmd.Process.Pid)
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(node.listen)

	child.stop()
	bed.waitClosed(node.listen)
	waitListenerFor(t, "the listener to end", proc.exited)
}

func TestPeerListenerPortInUseThenFreed(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	blocker, err := net.Listen("tcp", node.listen)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	bed := newListenerBed(t, node)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitLog("cannot listen on " + node.listen)

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(node.logPath())
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), "cannot listen on "); n != 1 {
			t.Fatalf("bind failure logged %d times, want once:\n%s", n, data)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	bed.waitLog("listening on " + node.listen)
	bed.waitListening(node.listen)
	data, err := os.ReadFile(node.logPath())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "cannot listen on "); n != 1 {
		t.Errorf("bind failure logged %d times after success, want once:\n%s", n, data)
	}
	if !strings.Contains(string(data), "listening on "+node.listen) {
		t.Errorf("log lacks the success line:\n%s", data)
	}
}

func TestPeerListenerFollowsChangedListenAddress(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	bed := newListenerBed(t, node)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(node.listen)

	newAddr := listenerLoopbackAddr(t)
	data, err := os.ReadFile(node.machinesPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), node.listen, newAddr, 1)
	if updated == string(data) {
		t.Fatal("machines.toml did not hold the old listen address")
	}
	tmp := node.machinesPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, node.machinesPath); err != nil {
		t.Fatal(err)
	}
	bed.waitClosed(node.listen)
	bed.waitListening(newAddr)
	if proc.exited() {
		t.Fatal("the listener ended when its listen address changed")
	}
	if got := recordedPID(node.lockPath()); got != proc.cmd.Process.Pid {
		t.Fatalf("recorded PID = %d, want %d", got, proc.cmd.Process.Pid)
	}
}

func TestPeerListenerSIGTERMFinishesStoredRequest(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	release, err := bed.st.LockDelivery("worker")
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	sent := make(chan peer.Result, 1)
	go func() {
		sent <- bed.send(sender, receiver, "worker", "stored before SIGTERM ends", listenerWait)
	}()
	waitListenerFor(t, "the request to hold the listener busy", func() bool {
		held, err := lifecycle.HoldsAnyLock(proc.cmd.Process.Pid, []string{receiver.busyPath()})
		return err == nil && held
	})

	if err := proc.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	bed.waitClosed(receiver.listen)
	if proc.exited() {
		t.Fatal("the listener ended while a request was being stored")
	}
	released = true
	release()
	select {
	case res := <-sent:
		if res.Outcome != peer.Stored {
			t.Fatalf("Send = %+v, want Stored", res)
		}
	case <-time.After(listenerWait):
		t.Fatal("the request did not finish after SIGTERM")
	}
	waitListenerFor(t, "the listener to end after the request", proc.exited)
	msgs, err := bed.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != "stored before SIGTERM ends" {
		t.Fatalf("worker mailbox = %+v, want the stored request", msgs)
	}
}

func TestPeerListenerTwoStartsLeaveOne(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	bed := newListenerBed(t, node)
	bed.register("worker", os.Getpid())
	first := bed.startListener(bed.bin)
	second := bed.startListener(bed.bin)

	var exited, running *runningListener
	waitListenerFor(t, "one of two starts to exit", func() bool {
		switch {
		case first.exited() && !second.exited():
			exited, running = first, second
			return true
		case second.exited() && !first.exited():
			exited, running = second, first
			return true
		case first.exited() && second.exited():
			t.Fatal("both listener starts exited")
		}
		return false
	})
	bed.waitRunning(running)
	bed.waitListening(node.listen)
	if first.exited() && second.exited() {
		t.Fatal("both listeners ended")
	}
	if !exited.exited() {
		t.Error("the losing start is still running")
	}
}

func TestPeerListenerAgentStartingDuringExitKeepsOneRunning(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	child := startChild(t)
	bed.register("worker", child.cmd.Process.Pid)
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	release, err := bed.st.LockDelivery("worker")
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	sent := make(chan peer.Result, 1)
	go func() {
		sent <- bed.send(sender, receiver, "worker", "stored while exiting", listenerWait)
	}()
	waitListenerFor(t, "the request to hold the listener busy", func() bool {
		held, err := lifecycle.HoldsAnyLock(proc.cmd.Process.Pid, []string{receiver.busyPath()})
		return err == nil && held
	})

	// The last live agent ends; the listener closes its port but waits for the
	// request being stored.
	child.stop()
	bed.waitClosed(receiver.listen)

	// A new agent and a start arrive while the old process still holds the lock.
	bed.register("manager", os.Getpid())
	trigger := bed.command(bed.bin, "peer-listener")
	if out, err := trigger.CombinedOutput(); err == nil {
		t.Fatalf("a second listener started while the first held the lock: %s", out)
	}

	released = true
	release()
	select {
	case res := <-sent:
		if res.Outcome != peer.Stored {
			t.Fatalf("Send = %+v, want Stored", res)
		}
	case <-time.After(listenerWait):
		t.Fatal("the request did not finish")
	}

	bed.waitListening(receiver.listen)
	if proc.exited() {
		t.Fatal("the listener ended while an agent was live")
	}
	if got := recordedPID(receiver.lockPath()); got != proc.cmd.Process.Pid {
		t.Fatalf("recorded listener PID = %d, want the surviving %d", got, proc.cmd.Process.Pid)
	}
	res := bed.send(sender, receiver, "manager", "after the exit", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after exit = %+v, want Stored", res)
	}
}

func TestSetupReplacesIdlePeerListener(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	bed.stopRecordedListener()
	oldBin := bed.copyBinary("old")
	newBin := bed.copyBinary("new")
	old := bed.startListener(oldBin)
	oldPid := bed.waitRunning(old)
	bed.waitListening(receiver.listen)

	out := bed.run(newBin, "skill", "setup")
	want := fmt.Sprintf("%-20s replaced\n", "Peer listener")
	if !strings.Contains(out, want) {
		t.Errorf("setup output lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "warning") {
		t.Errorf("setup warned:\n%s", out)
	}
	waitListenerFor(t, "the listener to be replaced", func() bool {
		pid := recordedPID(receiver.lockPath())
		return pid > 1 && pid != oldPid
	})
	newPid := recordedPID(receiver.lockPath())
	if got := commandLine(newPid); got != newBin+" peer-listener" && got != resolvedPath(newBin)+" peer-listener" {
		t.Fatalf("new peer listener runs %q, want %s peer-listener", got, newBin)
	}
	bed.waitListening(receiver.listen)
	waitForPIDGone(t, oldPid)
	res := bed.send(sender, receiver, "worker", "after replacement", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after replacement = %+v, want Stored", res)
	}
	msgs, err := bed.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != "after replacement" {
		t.Fatalf("worker mailbox = %+v, want the message after replacement", msgs)
	}
}

func TestSetupReplacesPeerListenerAfterDelivery(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	bed.stopRecordedListener()
	oldBin := bed.copyBinary("old")
	newBin := bed.copyBinary("new")
	old := bed.startListener(oldBin)
	oldPid := bed.waitRunning(old)
	bed.waitListening(receiver.listen)

	release, err := bed.st.LockDelivery("worker")
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	sent := make(chan peer.Result, 1)
	go func() {
		sent <- bed.send(sender, receiver, "worker", "stored during setup", listenerWait)
	}()
	waitListenerFor(t, "the request to hold the listener busy", func() bool {
		held, err := lifecycle.HoldsAnyLock(oldPid, []string{receiver.busyPath()})
		return err == nil && held
	})

	setup := bed.command(newBin, "skill", "setup")
	var out bytes.Buffer
	setup.Stdout, setup.Stderr = &out, &out
	if err := setup.Start(); err != nil {
		t.Fatal(err)
	}
	setupDone := make(chan error, 1)
	go func() { setupDone <- setup.Wait() }()
	t.Cleanup(func() { _ = setup.Process.Kill() })

	waitListenerFor(t, "setup to look at the listener", func() bool {
		return wasFrozen(oldPid)
	})
	if !syncKill(oldPid, 0) {
		t.Fatalf("setup killed the listener during a delivery; output:\n%s", out.String())
	}

	released = true
	release()
	select {
	case err := <-setupDone:
		if err != nil {
			t.Fatalf("setup: %v: %s", err, out.String())
		}
	case <-time.After(listenerWait):
		t.Fatalf("setup did not end; output:\n%s", out.String())
	}
	want := fmt.Sprintf("%-20s replaced\n", "Peer listener")
	if !strings.Contains(out.String(), want) {
		t.Errorf("setup output lacks %q:\n%s", want, out.String())
	}
	if strings.Contains(out.String(), "warning") {
		t.Errorf("setup warned:\n%s", out.String())
	}
	select {
	case res := <-sent:
		if res.Outcome != peer.Stored {
			t.Fatalf("Send = %+v, want Stored", res)
		}
	case <-time.After(listenerWait):
		t.Fatal("the delivery did not finish")
	}
	waitListenerFor(t, "the listener to be replaced", func() bool {
		pid := recordedPID(receiver.lockPath())
		return pid > 1 && pid != oldPid
	})
	newPid := recordedPID(receiver.lockPath())
	if got := commandLine(newPid); got != newBin+" peer-listener" && got != resolvedPath(newBin)+" peer-listener" {
		t.Fatalf("new peer listener runs %q, want %s peer-listener", got, newBin)
	}
	bed.waitListening(receiver.listen)
	waitForPIDGone(t, oldPid)
	msgs, err := bed.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != "stored during setup" {
		t.Fatalf("worker mailbox = %+v, want the one message stored during setup", msgs)
	}
}

func TestSessionStartStartsPeerListenerOnlyWhenWanted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		listen     string
		withPeer   bool
		wantCalled int
	}{
		{name: "listen and peer", listen: "127.0.0.1:29998", withPeer: true, wantCalled: 1},
		{name: "no listen", listen: "", withPeer: true, wantCalled: 0},
		{name: "no peer", listen: "127.0.0.1:29998", withPeer: false, wantCalled: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(t, false)
			content := "[self]\nid = \"local1111\"\n"
			if tc.listen != "" {
				content += fmt.Sprintf("listen = %q\n", tc.listen)
			}
			if tc.withPeer {
				content += fmt.Sprintf("\n[peers.rpi]\nid = \"rpi1111\"\naddress = %q\nkey = %q\n",
					"127.0.0.1:29997", "sha256:"+strings.Repeat("a", 64))
			}
			if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(a.Machines.Path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			a.startListener = func() error {
				calls++
				return nil
			}
			t.Setenv("RECADO_ADDR", "manager")
			t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
			mustExec(t, a, "", "hook", "fake", "session-start")
			if calls != tc.wantCalled {
				t.Errorf("startListener called %d times, want %d", calls, tc.wantCalled)
			}
		})
	}
}

func TestSessionStartIgnoresPeerListenerStartFailure(t *testing.T) {
	a, _ := newTestApp(t, false)
	content := fmt.Sprintf("[self]\nid = \"local1111\"\nlisten = %q\n\n[peers.rpi]\nid = \"rpi1111\"\naddress = %q\nkey = %q\n",
		"127.0.0.1:29998", "127.0.0.1:29997", "sha256:"+strings.Repeat("a", 64))
	if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Machines.Path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	a.startListener = func() error {
		calls++
		return errors.New("listener start failed")
	}
	t.Setenv("RECADO_ADDR", "manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	mustExec(t, a, "", "hook", "fake", "session-start")
	if calls != 1 {
		t.Errorf("startListener called %d times, want 1", calls)
	}
}

func TestMachineAddPinnedPeerStartsPeerListenerWhenAgentLive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		live     bool
		wantCall int
	}{
		{name: "agent live", live: true, wantCall: 1},
		{name: "no live agent", live: false, wantCall: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinFixture(t, peerConfig(pinLocalID, pinLocalListen), peerConfig(pinRemoteID, pinRemoteListen))
			if tc.live {
				st, err := f.local.store()
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Register(store.Agent{
					ID: "manager", Harness: "fake", PID: os.Getpid(), Started: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			f.local.startListener = func() error {
				calls++
				return nil
			}
			if _, _, err := execStreams(t, f.local, "y\n", "machine", "add", "rpi", "fake", "rpi"); err != nil {
				t.Fatalf("machine add: %v", err)
			}
			if calls != tc.wantCall {
				t.Errorf("startListener called %d times, want %d", calls, tc.wantCall)
			}
		})
	}
}

func TestPeerListenerStartsNothingWhenNotWanted(t *testing.T) {
	key := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name      string
		content   string
		withAgent bool
	}{
		{
			name:    "no listen and no peer",
			content: "[self]\nid = \"local1111\"\n",
		},
		{
			name:    "no peer",
			content: "[self]\nid = \"local1111\"\nlisten = \"127.0.0.1:29998\"\n",
		},
		{
			name: "no listen",
			content: fmt.Sprintf("[self]\nid = \"local1111\"\n\n[peers.rpi]\nid = \"rpi1111\"\naddress = %q\nkey = %q\n",
				"127.0.0.1:29997", key),
		},
		{
			name: "no live agent",
			content: fmt.Sprintf("[self]\nid = \"local1111\"\nlisten = \"127.0.0.1:29998\"\n\n[peers.rpi]\nid = \"rpi1111\"\naddress = %q\nkey = %q\n",
				"127.0.0.1:29997", key),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configDir := filepath.Join(dir, "config")
			machinesPath := filepath.Join(configDir, "recado", "machines.toml")
			if err := os.MkdirAll(filepath.Dir(machinesPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(machinesPath, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(dir, "state")
			ctx, cancel := context.WithTimeout(context.Background(), listenerWait)
			defer cancel()
			cmd := osExec.CommandContext(ctx, builtRecado(t), "peer-listener")
			cmd.Env = listenerEnv(dir, configDir, state)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("peer-listener = %v: %s", err, out)
			}
			if _, err := os.Stat(filepath.Join(state, "peer-listener")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("peer-listener state dir exists after nothing should start: %v", err)
			}
		})
	}
}

// stallBody opens a TLS connection, sends the headers and only half of a
// valid message body, and leaves the connection open.
func (b *listenerBed) stallBody(from, to *listenerNode, toAgent, body string) net.Conn {
	b.t.Helper()
	env, err := envelope.New(addr.Local("sender-agent"), addr.Local(toAgent), envelope.KindMessage, body, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	wire := env
	wire.From = addr.Address{Machine: from.id, Agent: env.From.Agent, Upstream: true}
	wire.To = addr.Address{Machine: to.id, Agent: env.To.Agent, Upstream: true}
	data, err := json.Marshal(wire)
	if err != nil {
		b.t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", to.listen, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{from.key.Certificate()},
		InsecureSkipVerify: true,
	})
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = conn.Close() })
	head := fmt.Sprintf("POST /v1/messages HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", to.listen, len(data))
	if _, err := io.WriteString(conn, head); err != nil {
		b.t.Fatal(err)
	}
	half := len(data) / 2
	if half < 1 {
		half = 1
	}
	if _, err := conn.Write(data[:half]); err != nil {
		b.t.Fatal(err)
	}
	return conn
}

func TestPeerListenerDeliversWhileAnotherPeerStallsMidBody(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	proc := bed.startListener(bed.bin)
	bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	stalled := bed.stallBody(sender, receiver, "worker", "stalled body")
	defer stalled.Close()
	time.Sleep(300 * time.Millisecond)

	res := bed.send(sender, receiver, "worker", "delivered while another stalls", 5*time.Second)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send while another Peer stalls = %+v, want Stored", res)
	}
	msgs, err := bed.st.Messages("worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Envelope.Body != "delivered while another stalls" {
		t.Fatalf("worker mailbox = %+v, want the delivered message", msgs)
	}
}

func TestSetupReplacesPeerListenerDuringStalledBody(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	bed.stopRecordedListener()
	oldBin := bed.copyBinary("old")
	newBin := bed.copyBinary("new")
	old := bed.startListener(oldBin)
	oldPid := bed.waitRunning(old)
	bed.waitListening(receiver.listen)

	stalled := bed.stallBody(sender, receiver, "worker", "stalled during setup")
	defer stalled.Close()
	time.Sleep(300 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	setup := osExec.CommandContext(ctx, newBin, "skill", "setup")
	setup.Env = bed.env
	out, err := setup.CombinedOutput()
	if err != nil {
		t.Fatalf("setup during a stalled request: %v: %s", err, out)
	}
	want := fmt.Sprintf("%-20s replaced\n", "Peer listener")
	if !strings.Contains(string(out), want) {
		t.Errorf("setup output lacks %q:\n%s", want, out)
	}
	waitListenerFor(t, "the listener to be replaced", func() bool {
		pid := recordedPID(receiver.lockPath())
		return pid > 1 && pid != oldPid
	})
	newPid := recordedPID(receiver.lockPath())
	if got := commandLine(newPid); got != newBin+" peer-listener" && got != resolvedPath(newBin)+" peer-listener" {
		t.Fatalf("new peer listener runs %q, want %s peer-listener", got, newBin)
	}
	bed.waitListening(receiver.listen)
	waitForPIDGone(t, oldPid)
	res := bed.send(sender, receiver, "worker", "after replacement", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after replacement = %+v, want Stored", res)
	}
}

func writeListenerMachinesFile(t *testing.T, node *listenerNode, data []byte) {
	t.Helper()
	tmp := node.machinesPath + ".test-tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, node.machinesPath); err != nil {
		t.Fatal(err)
	}
}

func logHas(path, part string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(data), part)
}

func TestPeerListenerKeepsServingThroughBrokenMachinesAndRecovers(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	valid, err := os.ReadFile(receiver.machinesPath)
	if err != nil {
		t.Fatal(err)
	}
	proc := bed.startListener(bed.bin)
	pid := bed.waitRunning(proc)
	bed.waitListening(receiver.listen)

	writeListenerMachinesFile(t, receiver, []byte("[self\n"))
	waitListenerFor(t, "the listener to log the broken machines.toml", func() bool {
		return proc.exited() || logHas(receiver.logPath(), "cannot read machines")
	})
	if proc.exited() {
		t.Fatalf("the listener ended on a broken machines.toml: %s", proc.out.String())
	}
	time.Sleep(1500 * time.Millisecond)
	if proc.exited() {
		t.Fatalf("the listener ended while machines.toml was broken: %s", proc.out.String())
	}
	data, err := os.ReadFile(receiver.logPath())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "cannot read machines"); n != 1 {
		t.Fatalf("read failure logged %d times while still broken, want once:\n%s", n, data)
	}
	conn, err := net.DialTimeout("tcp", receiver.listen, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("the listener closed its port while machines.toml was broken: %v", err)
	}
	_ = conn.Close()

	writeListenerMachinesFile(t, receiver, valid)
	bed.waitLog("can read machines again")
	bed.waitListening(receiver.listen)
	if got := recordedPID(receiver.lockPath()); got != pid {
		t.Fatalf("recorded listener PID = %d, want the same %d", got, pid)
	}
	res := bed.send(sender, receiver, "worker", "after repair", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after repair = %+v, want Stored", res)
	}

	writeListenerMachinesFile(t, receiver, []byte("[self\n"))
	waitListenerFor(t, "the listener to log the second read failure", func() bool {
		data, _ := os.ReadFile(receiver.logPath())
		return strings.Count(string(data), "cannot read machines") >= 2
	})
}

func TestPeerListenerStartsWithBrokenMachinesAndRecovers(t *testing.T) {
	receiver := newListenerNode(t, "receiver", "receiver1111", listenerLoopbackAddr(t))
	sender := newListenerNode(t, "sender", "sender1111", listenerLoopbackAddr(t))
	receiver.pin(sender)
	sender.pin(receiver)
	bed := newListenerBed(t, receiver)
	bed.register("worker", os.Getpid())
	valid, err := os.ReadFile(receiver.machinesPath)
	if err != nil {
		t.Fatal(err)
	}
	writeListenerMachinesFile(t, receiver, []byte("[self\n"))
	proc := bed.startListener(bed.bin)
	waitListenerFor(t, "the listener to log the broken machines.toml", func() bool {
		return proc.exited() || logHas(receiver.logPath(), "cannot read machines")
	})
	if proc.exited() {
		t.Fatalf("the listener ended on a broken machines.toml: %s", proc.out.String())
	}
	pid := bed.waitRunning(proc)
	if conn, err := net.DialTimeout("tcp", receiver.listen, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("the listener opened its port with an unreadable machines.toml")
	}
	time.Sleep(1500 * time.Millisecond)
	if proc.exited() {
		t.Fatalf("the listener ended while starting with broken machines.toml: %s", proc.out.String())
	}
	data, err := os.ReadFile(receiver.logPath())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "cannot read machines"); n != 1 {
		t.Fatalf("startup read failure logged %d times, want once:\n%s", n, data)
	}

	writeListenerMachinesFile(t, receiver, valid)
	bed.waitLog("can read machines again")
	bed.waitListening(receiver.listen)
	if got := recordedPID(receiver.lockPath()); got != pid {
		t.Fatalf("recorded listener PID = %d, want the same %d", got, pid)
	}
	res := bed.send(sender, receiver, "worker", "after repair at start", listenerWait)
	if res.Outcome != peer.Stored {
		t.Fatalf("Send after repair = %+v, want Stored", res)
	}
}

func TestSessionStartBesideRunningPeerListenerStartsNothing(t *testing.T) {
	a, _ := newTestApp(t, false)
	content := fmt.Sprintf("[self]\nid = \"local1111\"\nlisten = %q\n\n[peers.rpi]\nid = \"rpi1111\"\naddress = %q\nkey = %q\n",
		"127.0.0.1:29998", "127.0.0.1:29997", "sha256:"+strings.Repeat("a", 64))
	if err := os.MkdirAll(filepath.Dir(a.Machines.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Machines.Path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.Root, "peer-listener")
	if err := os.MkdirAll(dir, store.DirMode); err != nil {
		t.Fatal(err)
	}
	lock, err := store.LockFile(filepath.Join(dir, "listener.lock"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Unlock(lock)
	calls := 0
	a.startListener = func() error {
		calls++
		return nil
	}
	t.Setenv("RECADO_ADDR", "manager")
	t.Setenv("RECADO_PID", strconv.Itoa(os.Getpid()))
	mustExec(t, a, "", "hook", "fake", "session-start")
	if calls != 0 {
		t.Errorf("startListener called %d times beside a running listener, want 0", calls)
	}
}

func TestPeerListenerLogsErrorThatEndsIt(t *testing.T) {
	node := newListenerNode(t, "local", "local1111", listenerLoopbackAddr(t))
	other := newListenerNode(t, "other", "other1111", listenerLoopbackAddr(t))
	node.pin(other)
	bed := newListenerBed(t, node)
	bed.register("worker", os.Getpid())
	if err := os.MkdirAll(node.listenerDir(), store.DirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(node.lockPath(), store.DirMode); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := osExec.CommandContext(ctx, bed.bin, "peer-listener")
	cmd.Env = bed.env
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("peer-listener succeeded with a lock path that is a directory: %s", out)
	}
	if !logHas(node.logPath(), "error:") {
		data, err := os.ReadFile(node.logPath())
		t.Fatalf("listener log lacks the fatal error (%v): %q", err, data)
	}
}
