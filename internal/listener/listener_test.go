package listener

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

type listenerFixture struct {
	t    *testing.T
	st   *store.Store
	reg  *machine.Registry
	l    Listener
	path string
}

func newListenerFixture(t *testing.T, listen string) *listenerFixture {
	t.Helper()
	dir := t.TempDir()
	machinesPath := filepath.Join(dir, "config", "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(machinesPath), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := &machine.Registry{Path: machinesPath, Kinds: machine.DefaultKinds()}
	f := &listenerFixture{t: t, reg: reg, path: machinesPath}
	f.writeMachines(validMachines(listen))
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	f.st = st
	f.l = New(st, nil, reg)
	f.l.pollEvery = 5 * time.Millisecond
	f.l.now = func() time.Time { return time.Unix(1700000000, 0).UTC() }
	return f
}

func validMachines(listen string) string {
	return fmt.Sprintf("[self]\nid = \"local1111\"\nlisten = %q\n\n[peers.other]\nid = \"other1111\"\naddress = \"127.0.0.1:29997\"\nkey = %q\n",
		listen, "sha256:"+strings.Repeat("a", 64))
}

func (f *listenerFixture) writeMachines(data string) {
	f.t.Helper()
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listenerFixture) registerLiveAgent() {
	f.t.Helper()
	if err := f.st.Register(store.Agent{
		ID:      "worker",
		Harness: "fake",
		Name:    "worker",
		CWD:     "/work/worker",
		PID:     os.Getpid(),
		Started: time.Now().UTC(),
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listenerFixture) log() string {
	data, _ := os.ReadFile(f.l.logPath())
	return string(data)
}

func loopbackListenAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func listening(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func waitListener(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type listenerRun struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

func (f *listenerFixture) startRun(t *testing.T) *listenerRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &listenerRun{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(r.done)
		r.err = f.l.Run(ctx)
	}()
	t.Cleanup(func() { r.stop(t) })
	return r
}

func (r *listenerRun) exited() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *listenerRun) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case <-r.done:
		if r.err != nil {
			t.Errorf("Run = %v, want nil", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not stop")
	}
}

func TestBusyTrackerSharesTheMarkAcrossRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener.busy")
	b := &busyTracker{path: path}
	const requests = 4
	type acquired struct {
		release func()
		err     error
	}
	results := make(chan acquired, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := b.acquire()
			results <- acquired{release: release, err: err}
		}()
	}
	wg.Wait()
	close(results)
	var releases []func()
	for got := range results {
		if got.err != nil {
			t.Fatal(got.err)
		}
		releases = append(releases, got.release)
	}
	held, err := lifecycle.LockHeld(path)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("busy mark is free while requests are in progress")
	}
	for i, release := range releases {
		release()
		release()
		want := i < len(releases)-1
		held, err := lifecycle.LockHeld(path)
		if err != nil {
			t.Fatal(err)
		}
		if held != want {
			t.Fatalf("busy mark held after releasing request %d = %v, want %v", i+1, held, want)
		}
	}
}

func TestRunKeepsServingThroughBrokenMachinesAndRecovers(t *testing.T) {
	listen := loopbackListenAddr(t)
	f := newListenerFixture(t, listen)
	f.registerLiveAgent()
	valid := validMachines(listen)
	r := f.startRun(t)
	waitListener(t, "the listener to open its port", func() bool { return listening(listen) })

	f.writeMachines("[self\n")
	waitListener(t, "the broken machines.toml in the log", func() bool {
		return strings.Contains(f.log(), "cannot read machines.toml:")
	})
	if r.exited() {
		t.Fatalf("the listener ended on a broken machines.toml: %v", r.err)
	}
	time.Sleep(20 * f.l.pollEvery)
	if n := strings.Count(f.log(), "cannot read machines.toml:"); n != 1 {
		t.Fatalf("read failure logged %d times while still broken, want once:\n%s", n, f.log())
	}
	if !listening(listen) {
		t.Fatal("the listener closed its port while machines.toml was broken")
	}

	f.writeMachines(valid)
	waitListener(t, "the repaired machines.toml in the log", func() bool {
		return strings.Contains(f.log(), "can read machines again")
	})
	waitListener(t, "the listener to keep its port open", func() bool { return listening(listen) })
	if r.exited() {
		t.Fatalf("the listener ended after machines.toml was repaired: %v", r.err)
	}

	f.writeMachines("[self\n")
	waitListener(t, "the second broken machines.toml in the log", func() bool {
		return strings.Count(f.log(), "cannot read machines.toml:") >= 2
	})
}

func TestRunStartsWithBrokenMachinesAndRecovers(t *testing.T) {
	listen := loopbackListenAddr(t)
	f := newListenerFixture(t, listen)
	f.registerLiveAgent()
	valid := validMachines(listen)
	f.writeMachines("[self\n")
	r := f.startRun(t)
	waitListener(t, "the broken machines.toml in the log", func() bool {
		return strings.Contains(f.log(), "cannot read machines.toml:")
	})
	if r.exited() {
		t.Fatalf("the listener ended on a broken machines.toml: %v", r.err)
	}
	if listening(listen) {
		t.Fatal("the listener opened its port with an unreadable machines.toml")
	}
	time.Sleep(20 * f.l.pollEvery)
	if n := strings.Count(f.log(), "cannot read machines.toml:"); n != 1 {
		t.Fatalf("startup read failure logged %d times, want once:\n%s", n, f.log())
	}

	f.writeMachines(valid)
	waitListener(t, "the repaired machines.toml in the log", func() bool {
		return strings.Contains(f.log(), "can read machines again")
	})
	waitListener(t, "the listener to open its port after repair", func() bool { return listening(listen) })
	if r.exited() {
		t.Fatalf("the listener ended after machines.toml was repaired: %v", r.err)
	}
}

func TestRunNamesWhatCouldNotBeRead(t *testing.T) {
	t.Run("machines.toml", func(t *testing.T) {
		f := newListenerFixture(t, loopbackListenAddr(t))
		f.registerLiveAgent()
		f.writeMachines("[self\n")
		f.startRun(t)
		waitListener(t, "machines.toml in the failed read line", func() bool {
			return strings.Contains(f.log(), "cannot read machines.toml:")
		})
	})
	t.Run("registry", func(t *testing.T) {
		f := newListenerFixture(t, loopbackListenAddr(t))
		if err := os.WriteFile(filepath.Join(f.st.Root(), "agents"), []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.startRun(t)
		waitListener(t, "the registry in the failed read line", func() bool {
			return strings.Contains(f.log(), "cannot read the registry:")
		})
	})
	t.Run("key", func(t *testing.T) {
		f := newListenerFixture(t, loopbackListenAddr(t))
		f.registerLiveAgent()
		if err := os.WriteFile(peer.KeyPath(f.path), []byte("not a key"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.startRun(t)
		waitListener(t, "the key in the failed read line", func() bool {
			return strings.Contains(f.log(), "cannot read the key:")
		})
	})
}

func TestRunQuietWhenLockIsHeld(t *testing.T) {
	t.Run("existing log is not touched", func(t *testing.T) {
		f := newListenerFixture(t, loopbackListenAddr(t))
		f.registerLiveAgent()
		if err := os.MkdirAll(f.l.dir(), store.DirMode); err != nil {
			t.Fatal(err)
		}
		const previous = "listening on earlier\n"
		if err := os.WriteFile(f.l.logPath(), []byte(previous), store.FileMode); err != nil {
			t.Fatal(err)
		}
		held, err := lifecycle.Lock(f.l.lockPath())
		if err != nil {
			t.Fatal(err)
		}
		defer store.Unlock(held)
		if err := f.l.Run(context.Background()); err == nil {
			t.Fatal("Run succeeded while the lock was held")
		}
		data, err := os.ReadFile(f.l.logPath())
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); got != previous {
			t.Errorf("log = %q, want unchanged %q", got, previous)
		}
	})
	t.Run("no log is created", func(t *testing.T) {
		f := newListenerFixture(t, loopbackListenAddr(t))
		f.registerLiveAgent()
		if err := os.MkdirAll(f.l.dir(), store.DirMode); err != nil {
			t.Fatal(err)
		}
		held, err := lifecycle.Lock(f.l.lockPath())
		if err != nil {
			t.Fatal(err)
		}
		defer store.Unlock(held)
		if err := f.l.Run(context.Background()); err == nil {
			t.Fatal("Run succeeded while the lock was held")
		}
		if _, err := os.Stat(f.l.logPath()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("log exists after losing the lock: %v", err)
		}
	})
}

func TestLookingAgainEndsQuietlyWhenAnotherListenerHasTheLock(t *testing.T) {
	f := newListenerFixture(t, loopbackListenAddr(t))
	f.registerLiveAgent() // so that the second look still wants a listener
	if err := os.MkdirAll(f.l.dir(), store.DirMode); err != nil {
		t.Fatal(err)
	}
	// Another listener takes the lock once this one has let go of it: this one's
	// is another file, so that letting go does not free the other's.
	other, err := lifecycle.Lock(f.l.lockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Unlock(other)
	mine, err := lifecycle.Lock(filepath.Join(f.l.dir(), "mine.lock"))
	if err != nil {
		t.Fatal(err)
	}
	log := openLog(f.l.logPath(), f.l.clock)
	keep, err := f.l.releaseAndLookAgain(&mine, log)
	if keep || err != nil || mine != nil {
		t.Errorf("releaseAndLookAgain = %v, %v, lock %v; want it to end with no error and no lock", keep, err, mine)
	}
	if got := f.log(); got != "" {
		t.Errorf("log = %q, want no line", got)
	}
}
