// Package listener runs the one background process that accepts Peer
// deliveries for a state directory.
package listener

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/lifecycle"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

// Command is the hidden command that runs the listener.
const Command = "peer-listener"

const (
	dirName             = "peer-listener"
	baseName            = "listener"
	defaultPollInterval = 500 * time.Millisecond
	shutdownWait        = 30 * time.Second
)

// Listener owns Peer listener lifecycle for a state directory. Start launches
// a detached listener; nil launches the recado hidden command.
type Listener struct {
	delivery  *deliver.Service
	Start     func() error
	StopWait  time.Duration
	now       func() time.Time // tests inject a clock; nil uses time.Now
	pollEvery time.Duration    // zero uses the default
}

// New returns a Listener delivering through svc.
func New(st *store.Store, harnesses harness.Set, machines *machine.Registry) Listener {
	return Listener{delivery: &deliver.Service{Store: st, Harnesses: harnesses, Machines: machines}}
}

func (l Listener) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l Listener) pollInterval() time.Duration {
	if l.pollEvery > 0 {
		return l.pollEvery
	}
	return defaultPollInterval
}

func (l Listener) dir() string {
	return filepath.Join(l.delivery.Store.Root(), dirName)
}

func (l Listener) base() string {
	return filepath.Join(l.dir(), baseName)
}

func (l Listener) lockPath() string { return l.base() + ".lock" }
func (l Listener) logPath() string  { return l.base() + ".log" }
func (l Listener) busyPath() string { return l.base() + ".busy" }

const (
	readMachines = "machines.toml"
	readRegistry = "the registry"
	readKey      = "the key"
)

// readError names what could not be read.
type readError struct {
	what string
	err  error
}

func (e readError) Error() string { return e.what + ": " + e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// wanted reports whether the listener should run now, and the listen address
// it must use.
func wanted(st *store.Store, machines *machine.Registry) (string, bool, error) {
	if st == nil || machines == nil {
		return "", false, nil
	}
	listen, err := machines.SelfListen()
	if err != nil {
		return "", false, readError{readMachines, err}
	}
	if listen == "" {
		return "", false, nil
	}
	peers, err := machines.ListPeers()
	if err != nil {
		return "", false, readError{readMachines, err}
	}
	if len(peers) == 0 {
		return "", false, nil
	}
	live, err := liveAgent(st)
	if err != nil {
		return "", false, readError{readRegistry, err}
	}
	return listen, live, nil
}

// needed reports whether the listener belongs running now: wanted, or its
// configuration or registry unreadable while a local agent lives. It returns
// the configured listen address and any read error so the caller can log it.
func (l Listener) needed() (listen string, run bool, readErr error) {
	listen, ok, err := wanted(l.delivery.Store, l.delivery.Machines)
	if err == nil {
		return listen, ok, nil
	}
	live, liveErr := liveAgent(l.delivery.Store)
	return listen, liveErr != nil || live, err
}

func liveAgent(st *store.Store) (bool, error) {
	if st == nil {
		return false, nil
	}
	agents, _, err := st.List(nil)
	if err != nil {
		return false, err
	}
	for _, agent := range agents {
		if agent.Live() {
			return true, nil
		}
	}
	return false, nil
}

func (l Listener) start() error {
	if l.Start != nil {
		return l.Start()
	}
	return lifecycle.StartDetached([]string{Command}, "RECADO_STATE_DIR="+l.delivery.Store.Root())
}

// EnsureRunning starts the listener when it is wanted, or when the machines
// cannot be read but a local agent is live, and no listener already holds the
// instance lock. A listener left paused by an interrupted replacement is
// resumed first.
func (l Listener) EnsureRunning() error {
	if _, run, _ := l.needed(); !run {
		return nil
	}
	l.instanceFor().ThawFromRecord()
	held, err := l.lockHeld()
	if err != nil {
		return err
	}
	if held {
		return nil
	}
	return l.start()
}

func (l Listener) lockHeld() (bool, error) {
	if _, err := os.Stat(l.dir()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return lifecycle.LockHeld(l.lockPath())
}

// Run holds the instance lock, opens the configured listen address while the
// [self] listen is set, a Peer is pinned and a local agent is live, and ends
// when that stops being true. SIGTERM finishes the request being stored first.
func (l Listener) Run(ctx context.Context) (err error) {
	if _, run, _ := l.needed(); !run {
		return nil
	}
	if err := os.MkdirAll(l.dir(), store.DirMode); err != nil {
		return err
	}
	lock, lockErr := lifecycle.Lock(l.lockPath())
	if lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) {
			return lockErr
		}
		openLog(l.logPath(), l.clock).line("error: %v", lockErr)
		return lockErr
	}
	defer func() {
		if lock != nil {
			store.Unlock(lock)
		}
	}()
	log := openLog(l.logPath(), l.clock)
	defer func() {
		if err != nil {
			log.line("error: %v", err)
		}
	}()
	if err := lifecycle.WriteRecord(lock); err != nil {
		return err
	}
	server := &peer.Server{
		Service:  l.delivery,
		Machines: l.delivery.Machines,
		Log:      log,
	}
	busy := &busyTracker{path: l.busyPath()}
	server.BeforeStore = busy.acquire
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stopSignals()

	var current *serving
	for {
		if ctx.Err() != nil || sigCtx.Err() != nil {
			stopServing(current, shutdownWait)
			return nil
		}
		listen, run, readErr := l.needed()
		if readErr == nil && run && server.Key == nil {
			readErr = l.loadKey(server)
		}
		if readErr != nil {
			log.readFailure(readErr)
			if !run {
				stopServing(current, shutdownWait)
				return nil
			}
		} else {
			log.readable()
			if !run {
				stopServing(current, shutdownWait)
				current = nil
				keep, lookErr := l.releaseAndLookAgain(&lock, log)
				if lookErr != nil {
					return lookErr
				}
				if !keep {
					return nil
				}
				continue
			}
			current = ensureServing(server, current, listen, log)
		}
		var done <-chan struct{}
		if current != nil {
			done = current.done
		}
		timer := time.NewTimer(l.pollInterval())
		select {
		case <-ctx.Done():
			timer.Stop()
			stopServing(current, shutdownWait)
			return nil
		case <-sigCtx.Done():
			timer.Stop()
			stopServing(current, shutdownWait)
			return nil
		case <-done:
			timer.Stop()
			if current != nil {
				if err := current.err; err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.line("serve: %v", err)
				}
				current = nil
			}
		case <-timer.C:
		}
	}
}

// loadKey loads the listener key once the machines can be read and names it
// when the key cannot be read.
func (l Listener) loadKey(server *peer.Server) error {
	key, err := peer.Load(l.delivery.Machines.Path)
	if err != nil {
		return readError{readKey, err}
	}
	server.Key = key
	return nil
}

// releaseAndLookAgain lets go of the instance lock before looking again, so an
// agent that starts while this process exits sees a free lock and starts a
// new listener, or is seen here and this process keeps running.
func (l Listener) releaseAndLookAgain(lock **os.File, log *logFile) (bool, error) {
	store.Unlock(*lock)
	*lock = nil
	_, run, readErr := l.needed()
	if readErr != nil {
		log.readFailure(readErr)
		if !run {
			return false, nil
		}
	} else if !run {
		return false, nil
	}
	f, err := lifecycle.TryLock(l.lockPath())
	if err != nil {
		return false, err
	}
	if f == nil {
		return false, nil // another listener took its place
	}
	*lock = f
	if err := lifecycle.WriteRecord(*lock); err != nil {
		return false, err
	}
	return true, nil
}

// ensureServing opens the configured listen address, moving off another one
// first, and returns the serving listener.
func ensureServing(server *peer.Server, current *serving, listen string, log *logFile) *serving {
	if current != nil && current.addr != listen {
		stopServing(current, shutdownWait)
		current = nil
	}
	if current != nil {
		return current
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.bindFailure(listen, err)
		return nil
	}
	srv := server.HTTPServer()
	srv.ErrorLog = stdlog.New(io.Discard, "", 0)
	s := &serving{addr: listen, srv: srv, done: make(chan struct{})}
	go func() {
		s.err = srv.ServeTLS(ln, "", "")
		close(s.done)
	}()
	log.listening(listen)
	return s
}

type serving struct {
	addr string
	srv  *http.Server
	done chan struct{}
	err  error
}

// stopServing closes the port and waits for a request being stored to finish.
func stopServing(s *serving, wait time.Duration) {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err != nil {
		_ = s.srv.Close()
	}
	<-s.done
}

// busyTracker holds the busy lock while any request is storing or delivering,
// so replacement can tell an in-progress request from an idle process. Several
// requests share one lock through a count, so they proceed side by side.
type busyTracker struct {
	path  string
	mu    sync.Mutex
	count int
	lock  *os.File
}

func (b *busyTracker) acquire() (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.count == 0 {
		f, err := store.LockFile(b.path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			return nil, err
		}
		b.lock = f
	}
	b.count++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.count--
			if b.count == 0 {
				store.Unlock(b.lock)
				b.lock = nil
			}
		})
	}, nil
}

// Replace stops a running listener in this state directory and starts one from
// this binary in its place, never in the middle of a request it is storing.
func (l Listener) Replace() (bool, error) {
	if _, err := os.Stat(l.dir()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	instance := l.instanceFor()
	instance.Thaw()
	pid, err := instance.Identify()
	lockPath := l.lockPath()
	stillOld := func(cause error) error {
		return fmt.Errorf("the peer listener still runs the old binary: %w. To stop it, kill the process that holds %s (lsof shows it)", cause, lockPath)
	}
	if err != nil {
		return false, stillOld(err)
	}
	if pid == 0 {
		return false, nil
	}
	end, err := instance.Stop(pid)
	if errors.Is(err, lifecycle.ErrBusy) {
		err = fmt.Errorf("%w; rerun recado skill setup once it ends", err)
	}
	if err != nil {
		return false, stillOld(err)
	}
	switch end {
	case lifecycle.EndingExited:
		return false, nil
	case lifecycle.EndingSuperseded:
		return true, nil
	}
	if _, ok, err := wanted(l.delivery.Store, l.delivery.Machines); err != nil {
		return false, stillOld(err)
	} else if !ok {
		return false, nil
	}
	if err := instance.StartAfter(pid); err != nil {
		return false, fmt.Errorf("the peer listener was stopped but a new one did not start: %w. The next session start starts one; see %s", err, l.logPath())
	}
	return true, nil
}

func (l Listener) instanceFor() lifecycle.Instance {
	return lifecycle.Instance{
		LockPath: l.lockPath(),
		Args:     []string{Command},
		Start:    l.start,
		Busy: func(pid int, frozen bool) (bool, error) {
			if !frozen {
				return false, nil
			}
			return lifecycle.HoldsAnyLock(pid, []string{l.busyPath()})
		},
		StopWait: l.StopWait,
	}
}
