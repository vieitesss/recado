// Package relay pulls remote outboxes into local mailboxes.
package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

// Relay owns Sender enrollment and the Relay lifecycle for each Machine.
// Start launches a detached relay; nil launches the recado relay command.
type Relay struct {
	Delivery            *deliver.Service
	Start               func(machine string) error
	Now                 func() time.Time       // defaults to time.Now; tests inject a clock
	Hostname            func() (string, error) // defaults to os.Hostname; tests inject one
	StopWait            time.Duration          // limit of Replace's waits; zero means the default
	SenderCheckInterval time.Duration          // zero means the default
	saveCursor          func(base string, n int64) error
}

func (r Relay) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// formatTime is the RFC 3339 UTC timestamp relay logs use.
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func paths(root, machine string) (string, error) {
	if _, err := addr.Parse("recado://" + machine + "/agent"); err != nil || machine == "local" {
		return "", fmt.Errorf("invalid machine %q", machine)
	}
	dir := filepath.Join(root, "relay")
	if err := os.MkdirAll(dir, store.DirMode); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, store.DirMode); err != nil {
		return "", err
	}
	return filepath.Join(dir, machine), nil
}

// Enroll records id as a Sender for machine and starts its Relay if the
// instance lock is free. The senders lock serializes this with the Relay's
// final exit check.
func (r Relay) Enroll(machine, id string) error {
	if !addr.ValidID(id) {
		return fmt.Errorf("invalid sender %q", id)
	}
	base, err := paths(r.Delivery.Store.Root(), machine)
	if err != nil {
		return err
	}
	r.thawRelayForEnroll(machine, base)
	f, err := lockSenders(base + ".senders")
	if err != nil {
		return err
	}
	defer store.Unlock(f)
	if err := store.TrimTail(f); err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSuffix(line, "\r") == id {
			found = true
			break
		}
	}
	if !found {
		if _, err = f.WriteString(id + "\n"); err != nil {
			return err
		}
	}
	lock, err := tryInstanceLock(base + ".lock")
	if lock == nil {
		return err
	}
	store.Unlock(lock)
	return r.startRelay(machine)
}

// tryInstanceLock takes the instance lock at path if it is free. It returns
// neither a lock nor an error if another process holds it.
func tryInstanceLock(path string) (*os.File, error) {
	lock, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return lock, err
}

// EnrollConfigured records id as a Sender for every configured Machine and
// starts each Relay whose instance lock is free.
func (r Relay) EnrollConfigured(id string) {
	if r.Delivery.Machines == nil {
		return
	}
	machines, err := r.Delivery.Machines.List()
	if err != nil {
		return
	}
	for _, m := range machines {
		_ = r.Enroll(m.Name, id)
	}
}

// EnrollLive records self as a Sender for machine when self is a live local Agent.
func (r Relay) EnrollLive(machine string, self addr.Address) {
	if !self.IsLocal() {
		return
	}
	agent, err := r.Delivery.Store.Lookup(self.Agent)
	if err != nil || !agent.Live() {
		return
	}
	_ = r.Enroll(machine, agent.ID)
}

func (r Relay) startRelay(machine string) error {
	if r.Start != nil {
		return r.Start(machine)
	}
	return startDetached(r.Delivery.Store.Root(), machine)
}

func readCursor(base string) (int64, error) {
	b, err := os.ReadFile(base + ".cursor")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid relay cursor %q", b)
	}
	return n, nil
}
func writeCursor(base string, n int64) error {
	return replaceFile(base+".cursor", strconv.FormatInt(n, 10))
}

// The outbox id has a file of its own, so that the cursor file stays one
// integer an older recado can read.
func readOutboxID(base string) (string, error) {
	b, err := os.ReadFile(base + ".outbox-id")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(b)), err
}

// writeOutboxID saves id, or removes the saved one when id is empty.
func writeOutboxID(base, id string) error {
	if id != "" {
		return replaceFile(base+".outbox-id", id)
	}
	if err := os.Remove(base + ".outbox-id"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// replaceFile atomically replaces the file at path with one line.
func replaceFile(path, line string) error {
	return atomicfile.Write(path, []byte(line+"\n"), store.FileMode)
}

const (
	defaultSenderCheckInterval = 30 * time.Second
	skippedCursorSaveInterval  = time.Second
)

var errRelayStopping = errors.New("relay stopping")

// Run holds the instance lock and reconnects until the outbox is caught up and
// none of this machine's recorded senders is live.
func (r Relay) Run(ctx context.Context, machine string) (resultErr error) {
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stopSignals()
	now := r.now
	if err := (remote.Client{Machines: r.Delivery.Machines}).Validate(machine); err != nil {
		return err
	}
	base, err := paths(r.Delivery.Store.Root(), machine)
	if err != nil {
		return err
	}
	lock, err := store.LockFile(base+".lock", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return fmt.Errorf("relay %s already running: %w", machine, err)
	}
	log := openRelayLog(base+".log", now)
	instance := &relayInstance{relay: r, base: base, lock: lock, log: log}
	defer instance.releaseInstanceLockUnderSenders()
	defer func() {
		if resultErr != nil {
			log.failed("", resultErr)
		}
	}()
	id, err := r.Delivery.Machines.SelfID()
	if err != nil {
		return fmt.Errorf("installation id: %w", err)
	}
	names := &upstreamNames{id: id, machine: machine, hostname: r.Hostname, log: log, now: now}
	cursor, err := readCursor(base)
	if err != nil {
		log.noted(log.entry("", fmt.Errorf("relay cursor %s: %w; treating as 0", base+".cursor", err)))
		cursor = 0
	}
	if err := writeRecord(lock); err != nil {
		return err
	}
	delay := 200 * time.Millisecond
	p := &puller{svc: r.Delivery, machine: machine, names: names, base: base, cursor: cursor, dealt: &dealtWith{}, log: log, now: now, stopSignals: sigCtx.Done(), checkInterval: r.SenderCheckInterval, saveCursor: r.saveCursor}
	caughtUp := func() (bool, error) {
		exit, err := instance.mayExitAtWatermark()
		if err == nil {
			log.worked()
		}
		return exit, err
	}
	if exit, err := instance.mayExitAtStart(); err != nil || exit {
		return err
	}
	for {
		if sigCtx.Err() != nil {
			return nil
		}
		exit, err := instance.mayExitBeforePull()
		if err != nil {
			return err
		}
		if exit {
			return nil
		}
		// A Relay that never failed leaves its log empty: stderr is logged if the
		// try fails, or while it is slow to catch up.
		stderr := &connStderr{log: log}
		done, progressed, err := p.pull(ctx, stderr, func() (bool, error) {
			stderr.settle()
			return caughtUp()
		})
		stderr.settle()
		if done || ctx.Err() != nil || sigCtx.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(err, store.ErrOutboxReset):
			// The Relay goes on from the start: it has not failed.
			stderr.noted(err)
		case err != nil:
			stderr.failed(err)
		}
		if progressed {
			delay = 200 * time.Millisecond
		}
		if exit, err := instance.mayExitBeforePull(); err != nil {
			return err
		} else if exit {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-sigCtx.Done():
			return nil
		case <-time.After(delay):
		}
		delay *= 2
		if delay > 5*time.Second {
			delay = 5 * time.Second
		}
	}
}

type relayInstance struct {
	relay Relay
	base  string
	lock  *os.File
	log   *relayLog
}

// mayExitAtStart is mayExitBeforePull for a Relay that starts, which also
// prunes the senders file. The answer comes from the file as it was, so that
// pruned Senders still count as recorded.
func (r *relayInstance) mayExitAtStart() (bool, error) {
	path := r.base + ".senders"
	f, err := lockSenders(path)
	if err != nil {
		return false, err
	}
	defer store.Unlock(f)
	enrolled, live, err := liveSenders(f, r.relay.Delivery.Store, r.log)
	if err != nil {
		return false, err
	}
	exit := exitsBeforePull(enrolled, live)
	if exit {
		// Before the file is replaced: an Enroll can lock the new one at once,
		// and must then find no Relay.
		r.releaseInstanceLock()
	}
	// A senders file left unpruned does not stop deliveries.
	if err := pruneSenders(f, path, r.relay.Delivery.Store); err != nil {
		r.log.noted(r.log.entry("", fmt.Errorf("prune senders: %w", err)))
	}
	return exit, nil
}

// mayExitBeforePull reports whether the Relay may exit before reading the
// outbox.
func (r *relayInstance) mayExitBeforePull() (bool, error) {
	return r.mayExit(exitsBeforePull)
}

// exitsBeforePull: at least one Sender was recorded for this Machine and none
// is live.
func exitsBeforePull(enrolled, live bool) bool { return enrolled && !live }

// mayExitAtWatermark reports whether the Relay may exit once the outbox is
// caught up: no recorded Sender is live.
func (r *relayInstance) mayExitAtWatermark() (bool, error) {
	return r.mayExit(func(_, live bool) bool { return !live })
}

// mayExit checks the recorded Senders under the senders lock. On exit it
// releases the instance lock while still holding the senders lock, so an
// enrollment that arrives after this check starts a new Relay.
func (r *relayInstance) mayExit(shouldExit func(enrolled, live bool) bool) (bool, error) {
	f, err := lockSenders(r.base + ".senders")
	if err != nil {
		return false, err
	}
	defer store.Unlock(f)
	enrolled, live, err := liveSenders(f, r.relay.Delivery.Store, r.log)
	if err != nil {
		return false, err
	}
	if !shouldExit(enrolled, live) {
		return false, nil
	}
	r.releaseInstanceLock()
	return true, nil
}

func (r *relayInstance) releaseInstanceLock() {
	if r.lock == nil {
		return
	}
	store.Unlock(r.lock)
	r.lock = nil
}

// releaseInstanceLockUnderSenders lets go of the instance lock under the
// senders lock, as mayExit does, so an enrollment that arrives next starts a
// new Relay. Run calls it on every return, after pull has delivered and saved
// its cursor.
func (r *relayInstance) releaseInstanceLockUnderSenders() {
	f, err := lockSenders(r.base + ".senders")
	if err != nil {
		r.releaseInstanceLock()
		return
	}
	r.releaseInstanceLock()
	store.Unlock(f)
}

func liveSenders(f *os.File, st *store.Store, log *relayLog) (enrolled, live bool, err error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, false, err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return enrolled, live, nil
		}
		if err != nil {
			return false, false, err
		}
		id := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if !addr.ValidID(id) {
			if log != nil {
				log.noted(log.entry("", fmt.Errorf("senders file: skipping invalid sender %q", id)))
			}
			continue
		}
		enrolled = true
		if live {
			continue
		}
		a, err := st.Lookup(id)
		// A Sender with no entry or a damaged one is not live.
		var damaged *store.DamagedError
		if errors.Is(err, store.ErrUnknownAgent) || errors.As(err, &damaged) {
			continue
		}
		if err != nil {
			return false, false, err
		}
		if a.Live() {
			live = true
		}
	}
}

type pullStop struct {
	mu           sync.Mutex
	delivering   bool
	stopping     bool
	deliveryDone chan struct{}
	cancel       context.CancelFunc
}

func newPullStop(cancel context.CancelFunc) *pullStop {
	return &pullStop{deliveryDone: make(chan struct{}, 1), cancel: cancel}
}

func (s *pullStop) beginDelivery() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.delivering = true
	return true
}

// beginSave keeps a stop waiting while a frame's position is saved, including
// one that carries no envelope. It refuses to save after a stop when no
// delivery is pending.
func (s *pullStop) beginSave() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping && !s.delivering {
		return false
	}
	s.delivering = true
	return true
}

func (s *pullStop) endDelivery() {
	s.mu.Lock()
	s.delivering = false
	s.mu.Unlock()
	select {
	case s.deliveryDone <- struct{}{}:
	default:
	}
}

func (s *pullStop) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopping
}

func (s *pullStop) signal(ctx context.Context, stopWatch <-chan struct{}) {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	s.stopping = true
	s.mu.Unlock()
	for {
		s.mu.Lock()
		delivering := s.delivering
		s.mu.Unlock()
		if !delivering {
			break
		}
		select {
		case <-s.deliveryDone:
		case <-stopWatch:
			return
		case <-ctx.Done():
			return
		}
	}
	s.cancel()
}

func (s *pullStop) checkExit(mayExit func() (bool, error), flush func() error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return true
	}
	if s.delivering {
		return false
	}
	if flush != nil {
		if err := flush(); err != nil {
			return false
		}
	}
	exit, err := mayExit()
	if err != nil || !exit {
		return false
	}
	s.stopping = true
	s.cancel()
	return true
}

func (s *pullStop) caughtUp(mayExit func() (bool, error)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return true, nil
	}
	exit, err := mayExit()
	if err != nil {
		return false, err
	}
	if exit {
		s.stopping = true
	}
	return exit, nil
}

// pendingCursor keeps the skipped position while it waits for a periodic or
// explicit save, and serializes saves from the pull and sender-check goroutines.
type pendingCursor struct {
	mu       sync.Mutex
	save     func(n int64) error
	interval time.Duration
	lastSave time.Time
	pending  bool
	at       int64
	saved    int64
	wrote    bool
}

func newPendingCursor(save func(n int64) error, interval time.Duration, initial int64, now time.Time) *pendingCursor {
	return &pendingCursor{save: save, interval: interval, lastSave: now, saved: initial}
}

func (c *pendingCursor) persistLocked(n int64) error {
	if err := c.save(n); err != nil {
		return err
	}
	c.saved = n
	c.wrote = true
	return nil
}

func (c *pendingCursor) saveSkipped(n int64, now func() time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = true
	c.at = n
	at := now()
	if at.Sub(c.lastSave) < c.interval {
		return nil
	}
	if err := c.persistLocked(n); err != nil {
		return err
	}
	c.pending = false
	c.lastSave = at
	return nil
}

func (c *pendingCursor) saveNow(n int64, now func() time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.persistLocked(n); err != nil {
		return err
	}
	c.pending = false
	c.lastSave = now()
	return nil
}

func (c *pendingCursor) flush(now func() time.Time) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pending {
		return 0, false, nil
	}
	n := c.at
	if err := c.persistLocked(n); err != nil {
		return n, false, err
	}
	c.pending = false
	if now != nil {
		c.lastSave = now()
	}
	return n, true, nil
}

func (c *pendingCursor) lastSaved() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saved
}

func (c *pendingCursor) hasSaved() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wrote
}

// puller is what a Relay process keeps from one pull of its Machine's Outbox to
// the next.
type puller struct {
	svc           *deliver.Service
	machine       string
	names         *upstreamNames
	base          string // the path of the Machine's relay state, without a suffix
	cursor        int64
	dealt         *dealtWith
	log           io.Writer
	now           func() time.Time
	stopSignals   <-chan struct{}
	checkInterval time.Duration
	saveCursor    func(base string, n int64) error
}

// pull reads the Outbox from the cursor and delivers what it holds, until the
// connection ends or mayExit allows it once caught up. It reports whether the
// Relay may exit, and whether the cursor moved.
func (p *puller) pull(ctx context.Context, stderr io.Writer, mayExit func() (bool, error)) (done, progressed bool, err error) {
	p.names.refresh()
	accepted := p.names.list()
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	stream, err := (remote.Client{Machines: p.svc.Machines}).OutboxStream(streamCtx, p.machine, accepted, p.cursor, stderr)
	if err != nil {
		return false, false, err
	}
	defer stream.Close()
	stop := newPullStop(cancelStream)
	deliverCtx, cancelDeliver := context.WithCancel(ctx)
	defer cancelDeliver()
	saveCursor := p.saveCursor
	if saveCursor == nil {
		saveCursor = writeCursor
	}
	cursors := newPendingCursor(func(n int64) error { return saveCursor(p.base, n) }, skippedCursorSaveInterval, p.cursor, p.now())
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		interval := p.checkInterval
		if interval <= 0 {
			interval = defaultSenderCheckInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ctx.Done():
				return
			case <-p.stopSignals:
				cancelDeliver()
				stop.signal(ctx, stopWatch)
				return
			case <-ticker.C:
				if stop.checkExit(mayExit, func() error {
					_, _, err := cursors.flush(nil)
					return err
				}) {
					return
				}
			}
		}
	}()
	defer func() {
		close(stopWatch)
		<-watchDone
	}()
	failures, err := openFailureStore(p.base+".undeliverable-state", p.log, p.now())
	if err != nil {
		return false, false, err
	}
	// A file synced once in this pull already holds every message this pull
	// read from it; syncing it again for each of them only slows a replay.
	// Deliveries made during the pull sync their own appends.
	syncedFiles := map[string]bool{}
	outboxID, err := readOutboxID(p.base)
	if err != nil {
		return false, false, err
	}
	deliverFrame := func(env envelope.Envelope) (skipped bool, err error) {
		route := deliver.Route{
			AcceptedUpstream:   accepted,
			NoteBadAttachments: true,
			AlreadyDealt: func(id string) (string, error) {
				return p.dealt.holder(deliverCtx, p.svc.Store, p.base+".undeliverable", id, p.log, p.now())
			},
			Stored: func(agentID, msgID string) bool {
				return p.svc.Store.MailboxHolds(agentID, msgID)
			},
		}
		ans := p.svc.Accept(env, p.machine, route)
		if ans.Outcome == deliver.AlreadyHad {
			file := ans.File
			if file != "" {
				// The cursor passes the message once this returns nil, so it has
				// to be on disk. A file removed since it was read holds nothing
				// to wait for.
				if !syncedFiles[file] {
					err := p.svc.Store.SyncStored(file)
					if err == nil {
						syncedFiles[file] = true
					} else if !errors.Is(err, os.ErrNotExist) {
						return false, err
					}
				}
				if file == p.base+".undeliverable" {
					if err := deliverRecordedNotice(p.svc, failures, p.machine, p.base, ans.Envelope, p.now()); err != nil {
						return false, err
					}
				}
				p.dealt.add(env.ID, file)
			}
			return true, failures.clear(env.ID)
		}
		if ans.Outcome == deliver.Refused {
			if ans.Refusal == deliver.RefusedRecipient {
				if ans.Agent != "" && p.svc.Store.MailboxHolds(ans.Agent, env.ID) {
					p.dealt.add(env.ID, p.svc.Store.MailboxPath(ans.Agent))
				}
				cause := ans.Err
				var damaged *store.DamagedError
				if errors.As(cause, &damaged) {
					cause = fmt.Errorf("damaged registry entry: %w", cause)
				}
				return false, handleUnresolved(p.svc, failures, p.machine, p.base, ans.Envelope, cause, p.now(), p.dealt)
			}
			return false, ans.Err
		}
		p.recordDealt(env.ID, ans)
		if ans.Outcome == deliver.TryLater {
			return false, ans.Err
		}
		if ans.Outcome != deliver.Accepted {
			return false, fmt.Errorf("accept: unexpected outcome %d", ans.Outcome)
		}
		if err := failures.clear(env.ID); err != nil {
			return false, err
		}
		return false, nil
	}
	// A skipped message is one already on disk, so its position can wait for
	// the next save instead of rewriting the cursor for every message of a
	// replay. A delivered or newly recorded one is saved at once. The saved
	// cursor never passes a message that is not on disk.
	var frameSkipped bool
	defer func() {
		n, flushed, flushErr := cursors.flush(p.now)
		if flushErr != nil {
			if err == nil {
				err = flushErr
			} else {
				err = fmt.Errorf("%w; save cursor: %v", err, flushErr)
			}
			p.cursor = cursors.lastSaved()
		} else if flushed && p.cursor < n {
			p.cursor = n
		}
		if !cursors.hasSaved() {
			progressed = false
		}
	}()
	consumer := store.OutboxConsumer{
		Cursor:       &p.cursor,
		OutboxID:     outboxID,
		SaveOutboxID: func(id string) error { return writeOutboxID(p.base, id) },
		Deliver: func(env envelope.Envelope) error {
			if !stop.beginDelivery() {
				return errRelayStopping
			}
			skipped, err := deliverFrame(env)
			if err != nil {
				stop.endDelivery()
				return err
			}
			frameSkipped = skipped
			return nil
		},
		SaveCursor: func(n int64) error {
			if !stop.beginSave() {
				return errRelayStopping
			}
			defer stop.endDelivery()
			if frameSkipped {
				return cursors.saveSkipped(n, p.now)
			}
			return cursors.saveNow(n, p.now)
		},
		AfterFrame: func() {
			frameSkipped = false
			stop.endDelivery()
		},
		CaughtUp: func() (bool, error) {
			if !stop.beginSave() {
				return false, errRelayStopping
			}
			_, _, err := cursors.flush(p.now)
			stop.endDelivery()
			if err != nil {
				return false, err
			}
			return stop.caughtUp(mayExit)
		},
		Others: p.names.skipped,
	}
	idle, progressed, err := consumer.Consume(stream.Stdout)
	if stop.isStopping() {
		return true, progressed, nil
	}
	return idle, progressed, err
}

// deliver delivers a pulled envelope to its local recipient and records it in
// dealt once that mailbox has it, even if the delivery then failed.
func (p *puller) deliver(names []string, env envelope.Envelope) error {
	ans := p.svc.Accept(env, p.machine, deliver.Route{
		AcceptedUpstream:   names,
		NoteBadAttachments: true,
		Stored: func(agentID, msgID string) bool {
			return p.svc.Store.MailboxHolds(agentID, msgID)
		},
	})
	if ans.Outcome == deliver.Accepted || ans.Outcome == deliver.AlreadyHad || ans.Outcome == deliver.TryLater {
		p.recordDealt(env.ID, ans)
	}
	if ans.Outcome == deliver.Accepted || ans.Outcome == deliver.AlreadyHad {
		return nil
	}
	if ans.Err != nil {
		return ans.Err
	}
	return fmt.Errorf("deliver: unexpected outcome %d", ans.Outcome)
}

func (p *puller) recordDealt(id string, ans deliver.Answer) {
	switch ans.Outcome {
	case deliver.Accepted:
		if ans.Agent != "" {
			p.dealt.add(id, p.svc.Store.MailboxPath(ans.Agent))
		}
	case deliver.AlreadyHad:
		if ans.File != "" {
			p.dealt.add(id, ans.File)
		}
	case deliver.TryLater:
		if ans.Stored && ans.Agent != "" {
			p.dealt.add(id, p.svc.Store.MailboxPath(ans.Agent))
		}
	}
}
