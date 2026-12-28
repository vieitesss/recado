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
	Delivery     *deliver.Service
	Start        func() error
	StopWait     time.Duration
	Now          func() time.Time // defaults to time.Now; tests inject a clock
	PollInterval time.Duration    // zero uses the default
}

// New returns a Listener delivering through svc.
func New(st *store.Store, harnesses harness.Set, machines *machine.Registry) Listener {
	return Listener{Delivery: &deliver.Service{Store: st, Harnesses: harnesses, Machines: machines}}
}

func (l Listener) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l Listener) pollInterval() time.Duration {
	if l.PollInterval > 0 {
		return l.PollInterval
	}
	return defaultPollInterval
}

func (l Listener) dir() string {
	return filepath.Join(l.Delivery.Store.Root(), dirName)
}

func (l Listener) base() string {
	return filepath.Join(l.dir(), baseName)
}

func (l Listener) lockPath() string { return l.base() + ".lock" }
func (l Listener) logPath() string  { return l.base() + ".log" }
func (l Listener) busyPath() string { return l.base() + ".busy" }

// Wanted reports whether the listener should run now, and the listen address
// it must use.
func Wanted(st *store.Store, machines *machine.Registry) (string, bool, error) {
	if st == nil || machines == nil {
		return "", false, nil
	}
	listen, err := machines.SelfListen()
	if err != nil {
		return "", false, err
	}
	if listen == "" {
		return "", false, nil
	}
	peers, err := machines.ListPeers()
	if err != nil {
		return "", false, err
	}
	if len(peers) == 0 {
		return "", false, nil
	}
	agents, _, err := st.List(nil)
	if err != nil {
		return "", false, err
	}
	for _, agent := range agents {
		if agent.Live() {
			return listen, true, nil
		}
	}
	return listen, false, nil
}

// Start launches the hidden listener command detached from this process.
func Start(root string) error {
	return lifecycle.StartDetached([]string{Command}, "RECADO_STATE_DIR="+root)
}

func (l Listener) start() error {
	if l.Start != nil {
		return l.Start()
	}
	return Start(l.Delivery.Store.Root())
}

// Run holds the instance lock, opens the configured listen address while the
// [self] listen is set, a Peer is pinned and a local agent is live, and ends
// when that stops being true. SIGTERM finishes the request being stored first.
func (l Listener) Run(ctx context.Context) error {
	if _, ok, err := Wanted(l.Delivery.Store, l.Delivery.Machines); err != nil {
		return err
	} else if !ok {
		return nil
	}
	if err := os.MkdirAll(l.dir(), store.DirMode); err != nil {
		return err
	}
	lock, err := lifecycle.Lock(l.lockPath())
	if err != nil {
		return err
	}
	defer func() {
		if lock != nil {
			store.Unlock(lock)
		}
	}()
	if err := lifecycle.WriteRecord(lock); err != nil {
		return err
	}
	log := openLog(l.logPath(), l.now)
	key, err := peer.Load(l.Delivery.Machines.Path)
	if err != nil {
		return err
	}
	server := &peer.Server{
		Service:  l.Delivery,
		Machines: l.Delivery.Machines,
		Key:      key,
		Log:      log,
	}
	busy := &busyHandler{next: server, path: l.busyPath()}
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stopSignals()

	var current *serving
	for {
		if ctx.Err() != nil || sigCtx.Err() != nil {
			stopServing(current, shutdownWait)
			return nil
		}
		listen, ok, err := Wanted(l.Delivery.Store, l.Delivery.Machines)
		if err != nil {
			stopServing(current, shutdownWait)
			return err
		}
		if !ok {
			stopServing(current, shutdownWait)
			current = nil
			// Let go of the lock before looking again: an agent that starts
			// while this process exits sees a free lock and starts a new one,
			// or is seen here and this process keeps running.
			store.Unlock(lock)
			lock = nil
			if _, still, err := Wanted(l.Delivery.Store, l.Delivery.Machines); err != nil {
				return err
			} else if !still {
				return nil
			}
			f, err := lifecycle.TryLock(l.lockPath())
			if err != nil {
				return err
			}
			if f == nil {
				return nil // another listener took its place
			}
			lock = f
			if err := lifecycle.WriteRecord(lock); err != nil {
				return err
			}
			continue
		}
		if current != nil && current.addr != listen {
			stopServing(current, shutdownWait)
			current = nil
		}
		if current == nil {
			ln, err := net.Listen("tcp", listen)
			if err != nil {
				log.bindFailure(listen, err)
			} else {
				srv := server.HTTPServer()
				srv.Handler = busy
				srv.ErrorLog = stdlog.New(io.Discard, "", 0)
				s := &serving{addr: listen, srv: srv, done: make(chan struct{})}
				go func() {
					s.err = srv.ServeTLS(ln, "", "")
					close(s.done)
				}()
				log.listening(listen)
				current = s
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
		case <-timer.C:
		}
	}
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

// busyHandler serializes storing requests and holds the busy lock while one
// runs, so replacement can tell an in-progress request from an idle process.
type busyHandler struct {
	next http.Handler
	path string
	mu   sync.Mutex
}

func (h *busyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := store.LockFile(h.path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		http.Error(w, "peer listener busy", http.StatusServiceUnavailable)
		return
	}
	defer store.Unlock(f)
	h.next.ServeHTTP(w, r)
	// Flush the stored answer before letting replacement kill this process.
	_ = http.NewResponseController(w).Flush()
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
	if _, ok, err := Wanted(l.Delivery.Store, l.Delivery.Machines); err != nil {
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
