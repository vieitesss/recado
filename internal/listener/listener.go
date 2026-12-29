// Package listener runs the one background process of a state directory that
// accepts Peer deliveries and sends the messages held for Peers.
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
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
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
	defaultHeldFor      = 24 * time.Hour
)

// Listener owns Peer listener lifecycle for a state directory. Start launches
// a detached listener; nil launches the recado hidden command.
type Listener struct {
	delivery  *deliver.Service
	Start     func() error
	StopWait  time.Duration
	now       func() time.Time // tests inject a clock; nil uses time.Now
	pollEvery time.Duration    // zero uses the default
	// heldFor is how long held messages keep the process running after the last
	// local agent ended. retryFirst and retryMax bound the delay between tries.
	// Zero uses the default.
	heldFor, retryFirst, retryMax time.Duration
}

// New returns a Listener delivering through svc.
func New(st *store.Store, harnesses harness.Set, machines *machine.Registry) Listener {
	svc := &deliver.Service{Store: st, Harnesses: harnesses, Machines: machines}
	if machines != nil {
		svc.SendPeerContext = peer.SenderContext(machines)
	}
	return Listener{delivery: svc}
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
	readHeld     = "the held messages"
)

// readError names what could not be read.
type readError struct {
	what string
	err  error
}

func (e readError) Error() string { return e.what + ": " + e.err.Error() }
func (e readError) Unwrap() error { return e.err }

// wanted reports whether the port should be open now, and the listen address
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

// need is why the process belongs running now.
type need struct {
	listen string // the configured listen address, when it could be read
	serve  bool   // the port belongs open
	send   bool   // there are held messages to send
}

func (n need) run() bool { return n.serve || n.send }

// needed reports why the process belongs running now: the port is wanted, or
// its configuration or registry is unreadable while a local agent lives, or
// messages are held and the last local agent ended within the limit. It also
// returns any read error so the caller can log it.
func (l Listener) needed() (need, error) {
	listen, ok, err := wanted(l.delivery.Store, l.delivery.Machines)
	n := need{listen: listen, serve: ok}
	if err != nil {
		live, liveErr := liveAgent(l.delivery.Store)
		n.serve = liveErr != nil || live
	}
	_, queued, sendErr := l.sendable()
	if err == nil && sendErr != nil {
		err = sendErr
	}
	n.send = (sendErr != nil || len(queued) > 0) && l.withinLimit()
	return n, err
}

// sendable returns the pinned Peers and, for those with held messages, the
// newest one. Messages for a machine that is no longer pinned under that id are
// not sent. On a read error queued names every queue there is.
func (l Listener) sendable() (peers []machine.Peer, queued map[string]string, err error) {
	if l.delivery.Store == nil || l.delivery.Machines == nil {
		return nil, nil, nil
	}
	all, err := l.delivery.Store.HeldQueued()
	if err != nil {
		return nil, nil, readError{readHeld, err}
	}
	peers, err = l.delivery.Machines.ListPeers()
	if err != nil && len(all) > 0 {
		return nil, all, readError{readMachines, err}
	}
	queued = map[string]string{}
	for _, p := range peers {
		if newest := all[p.ID]; newest != "" {
			queued[p.ID] = newest
		}
	}
	return peers, queued, nil
}

func (l Listener) lastAgentPath() string { return filepath.Join(l.dir(), "last-agent") }
func (l Listener) retryPath() string     { return filepath.Join(l.dir(), "retry") }

func (l Listener) limit() time.Duration {
	if l.heldFor > 0 {
		return l.heldFor
	}
	return defaultHeldFor
}

// noteAgent records that a local agent is alive now, or has just ended.
func (l Listener) noteAgent() {
	if err := os.MkdirAll(l.dir(), store.DirMode); err != nil {
		return
	}
	_ = atomicfile.Write(l.lastAgentPath(), []byte(l.clock().UTC().Format(time.RFC3339Nano)), store.FileMode)
}

// withinLimit reports whether a local agent lives or the last one ended less
// than the limit ago. The time is kept on disk, so that it counts from the
// agent's end also across a restart or an update.
func (l Listener) withinLimit() bool {
	if live, err := liveAgent(l.delivery.Store); err != nil || live {
		return true
	}
	data, err := os.ReadFile(l.lastAgentPath())
	at, parseErr := time.Parse(time.RFC3339Nano, string(data))
	since := l.clock().Sub(at)
	// A time in the future, left by a clock set back, is no usable time.
	if err != nil || parseErr != nil || since < 0 {
		l.noteAgent() // none seen yet: count from now
		return true
	}
	return since < l.limit()
}

// Wake is for a session start and for a send that left its message held: the
// time limit counts again from now, a Peer left alone for its key is tried, and
// the process is started if it is not running.
func (l Listener) Wake() error {
	if _, queued, err := l.sendable(); err == nil && len(queued) > 0 {
		l.noteAgent()
		_ = atomicfile.Write(l.retryPath(), []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), store.FileMode)
	}
	return l.EnsureRunning()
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

// EnsureRunning starts the process when it is needed and none already holds the
// instance lock. A listener left paused by an interrupted replacement is
// resumed first.
func (l Listener) EnsureRunning() error {
	if n, _ := l.needed(); !n.run() {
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
// [self] listen is set, a Peer is pinned and a local agent is live, sends held
// messages until the limit after the last local agent, and ends when neither is
// wanted. SIGTERM finishes the request being stored first.
func (l Listener) Run(ctx context.Context) (err error) {
	if n, _ := l.needed(); !n.run() {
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

	send := l.newSender(log, busy.acquire)
	defer func() { send.stop(l.clock()) }()
	var noted time.Time
	var hadAgent bool
	var current *serving
	for {
		if ctx.Err() != nil || sigCtx.Err() != nil {
			stopServing(current, shutdownWait)
			return nil
		}
		n, readErr := l.needed()
		if readErr == nil && n.serve && server.Key == nil {
			readErr = l.loadKey(server)
		}
		if readErr != nil {
			log.readFailure(readErr)
			if !n.run() {
				stopServing(current, shutdownWait)
				return nil
			}
		} else {
			log.readable()
			if !n.run() {
				stopServing(current, shutdownWait)
				current = nil
				send.stop(l.clock())
				if peers, queued, err := l.sendable(); err == nil && len(queued) == 0 {
					send.tick(peers, queued, l.clock()) // log a Peer reached meanwhile
				}
				keep, lookErr := l.releaseAndLookAgain(&lock, log)
				if lookErr != nil {
					return lookErr
				}
				if !keep {
					return nil
				}
				continue
			}
			if n.serve {
				current = ensureServing(server, current, n.listen, log)
			} else {
				stopServing(current, shutdownWait)
				current = nil
			}
		}
		if peers, queued, err := l.sendable(); err == nil {
			// The agent's end is noted while there is something it keeps alive.
			if len(queued) == 0 {
				hadAgent = false
			} else if live, err := liveAgent(l.delivery.Store); err == nil {
				// While it lives, noted again now and then in case this process is killed.
				stale := live && time.Since(noted) >= min(time.Minute, l.limit()/10)
				if live != hadAgent || stale {
					l.noteAgent()
					noted, hadAgent = time.Now(), live
				}
			}
			if n.send || len(queued) == 0 {
				send.tick(peers, queued, l.clock())
			} else {
				send.stop(l.clock()) // the limit passed
			}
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
		case d := <-send.done:
			timer.Stop()
			send.finish(d, l.clock())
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
	n, readErr := l.needed()
	if readErr != nil {
		log.readFailure(readErr)
	}
	if !n.run() {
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
	if n, err := l.needed(); err != nil {
		return false, stillOld(err)
	} else if !n.run() {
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
