package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/envelope"
)

// HeldMessage is one whole envelope waiting for a Peer, with when it entered
// the Peer's queue and the last error sending it came to.
type HeldMessage struct {
	PeerID      string
	Envelope    envelope.Envelope
	HeldAt      time.Time
	LastError   string
	LastErrorAt time.Time
}

// HeldOutcome is what happened to a message that left a Peer's queue.
type HeldOutcome string

const (
	HeldStored  HeldOutcome = "stored"
	HeldRefused HeldOutcome = "refused"
)

// HeldResult is the outcome recorded for a waiting sender.
type HeldResult struct {
	Outcome HeldOutcome `json:"outcome"`
	Reason  string      `json:"reason,omitempty"`
}

// HeldWaitReport is what a sender still waiting on another process sees when
// its wait ends.
type HeldWaitReport struct {
	Result        HeldResult
	HasResult     bool
	OwnPresent    bool
	OwnLastError  string
	HeadLastError string
}

type heldDisk struct {
	Envelope    json.RawMessage `json:"envelope"`
	HeldAt      string          `json:"held_at"`
	LastError   string          `json:"last_error,omitempty"`
	LastErrorAt string          `json:"last_error_at,omitempty"`
}

// HeldWaiter marks a send command as waiting for its message in a Peer's
// queue. The waiting file is locked while the command waits, so the process
// draining the queue knows whether a refusal has a waiting command to tell.
type HeldWaiter struct {
	path string
	f    *os.File
}

// Close removes the waiter marker and releases its lock.
func (w *HeldWaiter) Close() {
	if w == nil || w.f == nil {
		return
	}
	_ = os.Remove(w.path)
	_ = syscall.Flock(int(w.f.Fd()), syscall.LOCK_UN)
	_ = w.f.Close()
	w.f = nil
}

const heldDirName = "held"

func validHeldName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

func (s *Store) heldPeerDir(peerID string) (string, error) {
	if !validHeldName(peerID) {
		return "", fmt.Errorf("invalid peer id %q", peerID)
	}
	base := filepath.Join(s.root, heldDirName)
	dir := filepath.Join(base, peerID)
	if err := ensureDir(base); err != nil {
		return "", err
	}
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Store) heldQueuePath(peerID string) (string, error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "queue.jsonl"), nil
}

func (s *Store) lockHeldQueue(peerID string) (func(), error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, err
	}
	f, err := LockFile(filepath.Join(dir, "queue.lock"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	return func() { Unlock(f) }, nil
}

// TryLockHeldSender takes the lock that allows only one process to send to a
// Peer at a time. ok is false when another process holds it.
func (s *Store) TryLockHeldSender(peerID string) (release func(), ok bool, err error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "drain.lock"), os.O_RDWR|os.O_CREATE, FileMode)
	if err != nil {
		return nil, false, err
	}
	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lock %s: %w", f.Name(), err)
	}
	return func() { Unlock(f) }, true, nil
}

// RegisterHeldWaiter marks that a send command is waiting for id in the
// Peer's queue. It must be called before the message is enqueued.
func (s *Store) RegisterHeldWaiter(peerID, id string) (*HeldWaiter, error) {
	if !validHeldName(id) {
		return nil, fmt.Errorf("invalid message id %q", id)
	}
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, err
	}
	waitDir := filepath.Join(dir, "waiting")
	if err := ensureDir(waitDir); err != nil {
		return nil, err
	}
	path := filepath.Join(waitDir, id)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, FileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return &HeldWaiter{path: path, f: f}, nil
}

// waiterActive checks under the queue lock whether a waiting command holds id's
// waiter file. A stale unlocked file is returned so the caller can remove it.
func waiterActive(dir, id string) (active bool, stalePath string, stale *os.File, err error) {
	path := filepath.Join(dir, "waiting", id)
	f, err := os.OpenFile(path, os.O_RDWR, FileMode)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil, nil
	}
	if err != nil {
		return false, "", nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return false, path, f, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true, "", nil, nil
	}
	return false, "", nil, err
}

func encodeHeldMessage(m HeldMessage) ([]byte, error) {
	line, err := m.Envelope.Line()
	if err != nil {
		return nil, err
	}
	d := heldDisk{
		Envelope:  json.RawMessage(bytes.TrimSuffix(line, []byte("\n"))),
		HeldAt:    m.HeldAt.UTC().Format(time.RFC3339Nano),
		LastError: m.LastError,
	}
	if !m.LastErrorAt.IsZero() {
		d.LastErrorAt = m.LastErrorAt.UTC().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func decodeHeldMessage(peerID string, line []byte) (HeldMessage, error) {
	var d heldDisk
	if err := json.Unmarshal(line, &d); err != nil {
		return HeldMessage{}, err
	}
	if len(d.Envelope) == 0 {
		return HeldMessage{}, errors.New("missing envelope")
	}
	env, err := envelope.Decode(d.Envelope)
	if err != nil {
		return HeldMessage{}, err
	}
	heldAt, err := time.Parse(time.RFC3339Nano, d.HeldAt)
	if err != nil {
		return HeldMessage{}, fmt.Errorf("held_at: %w", err)
	}
	m := HeldMessage{PeerID: peerID, Envelope: env, HeldAt: heldAt, LastError: d.LastError}
	if d.LastErrorAt != "" {
		at, err := time.Parse(time.RFC3339Nano, d.LastErrorAt)
		if err != nil {
			return HeldMessage{}, fmt.Errorf("last_error_at: %w", err)
		}
		m.LastErrorAt = at
	}
	return m, nil
}

func (s *Store) writeHeldFile(peerID string, msgs []HeldMessage) error {
	path, err := s.heldQueuePath(peerID)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, m := range msgs {
		line, err := encodeHeldMessage(m)
		if err != nil {
			return err
		}
		buf.Write(line)
	}
	pending, err := atomicfile.PrepareWithSync(path, buf.Bytes(), FileMode, s.fsync)
	if err != nil {
		return err
	}
	defer pending.Discard()
	if err := pending.Commit(); err != nil {
		return err
	}
	return s.syncDirs(path)
}

func (s *Store) setAsideDamaged(peerID string, lines [][]byte) error {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "damaged.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, FileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(FileMode); err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, line := range lines {
		buf.Write(bytes.TrimRight(line, "\r"))
		if len(line) == 0 || line[len(line)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := s.fsync(f); err != nil {
		return err
	}
	return s.syncDirs(path)
}

// readHeldLocked reads the queue while the caller holds its lock. Complete
// damaged lines are set aside and reported; the entries behind them stay.
func (s *Store) readHeldLocked(peerID, dir string) ([]HeldMessage, error) {
	path := filepath.Join(dir, "queue.jsonl")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var msgs []HeldMessage
	var damaged [][]byte
	var damagedErrs []string
	var damagedLines []int
	parts := bytes.Split(data, []byte("\n"))
	for i, line := range parts {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		complete := i < len(parts)-1 || bytes.HasSuffix(data, []byte("\n"))
		if !complete {
			damaged = append(damaged, line)
			damagedErrs = append(damagedErrs, "incomplete line")
			damagedLines = append(damagedLines, i+1)
			continue
		}
		m, err := decodeHeldMessage(peerID, line)
		if err != nil {
			damaged = append(damaged, line)
			damagedErrs = append(damagedErrs, err.Error())
			damagedLines = append(damagedLines, i+1)
			continue
		}
		msgs = append(msgs, m)
	}
	if len(damaged) > 0 {
		setAsideErr := s.setAsideDamaged(peerID, damaged)
		if s.Warn != nil {
			for i, cause := range damagedErrs {
				fmt.Fprintf(s.Warn, "warning: held/%s/queue.jsonl line %d: damaged entry set aside: %s\n",
					peerID, damagedLines[i], cause)
			}
			if setAsideErr != nil {
				fmt.Fprintf(s.Warn, "warning: held/%s/queue.jsonl: could not set damaged entry aside: %v\n",
					peerID, setAsideErr)
			}
		}
		if err := s.writeHeldFile(peerID, msgs); err != nil && s.Warn != nil {
			fmt.Fprintf(s.Warn, "warning: held/%s/queue.jsonl: could not rewrite after damaged entry: %v\n", peerID, err)
		}
	}
	return msgs, nil
}

// HeldForPeer returns the messages held for a Peer, oldest first.
func (s *Store) HeldForPeer(peerID string) ([]HeldMessage, error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.readHeldLocked(peerID, dir)
}

// ListHeld returns every held message in every Peer queue, oldest first.
func (s *Store) ListHeld() ([]HeldMessage, error) {
	base := filepath.Join(s.root, heldDirName)
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []HeldMessage
	for _, entry := range entries {
		if !entry.IsDir() || !validHeldName(entry.Name()) {
			continue
		}
		msgs, err := s.HeldForPeer(entry.Name())
		if err != nil {
			return nil, err
		}
		all = append(all, msgs...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].HeldAt.Before(all[j].HeldAt)
	})
	return all, nil
}

// EnqueueHeld saves a whole envelope at the end of the Peer's queue, on disk
// before it returns.
func (s *Store) EnqueueHeld(peerID string, env envelope.Envelope, now time.Time) error {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return err
	}
	defer release()
	msgs, err := s.readHeldLocked(peerID, dir)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Envelope.ID == env.ID {
			return nil
		}
	}
	msgs = append(msgs, HeldMessage{PeerID: peerID, Envelope: env, HeldAt: now.UTC()})
	return s.writeHeldFile(peerID, msgs)
}

// UpdateHeldError records the time and last error of a held message that
// could not be sent yet.
func (s *Store) UpdateHeldError(peerID, id, reason string, now time.Time) error {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return err
	}
	defer release()
	msgs, err := s.readHeldLocked(peerID, dir)
	if err != nil {
		return err
	}
	for i := range msgs {
		if msgs[i].Envelope.ID != id {
			continue
		}
		msgs[i].LastError = reason
		msgs[i].LastErrorAt = now.UTC()
		return s.writeHeldFile(peerID, msgs)
	}
	return nil
}

func (s *Store) writeHeldResult(dir, id string, res HeldResult) error {
	resDir := filepath.Join(dir, "result")
	if err := ensureDir(resDir); err != nil {
		return err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(resDir, id)
	pending, err := atomicfile.PrepareWithSync(path, data, FileMode, s.fsync)
	if err != nil {
		return err
	}
	defer pending.Discard()
	if err := pending.Commit(); err != nil {
		return err
	}
	return s.syncDirs(path)
}

// ResolveHeld removes id from the queue after outcome. When a send command is
// still waiting for id, it records the outcome for that command instead of
// leaving it to receive an undeliverable notice. notified says that a waiter
// was told.
func (s *Store) ResolveHeld(peerID, id string, outcome HeldOutcome, reason string) (notified, found bool, err error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return false, false, err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return false, false, err
	}
	defer release()
	msgs, err := s.readHeldLocked(peerID, dir)
	if err != nil {
		return false, false, err
	}
	at := -1
	for i := range msgs {
		if msgs[i].Envelope.ID == id {
			at = i
			break
		}
	}
	if at < 0 {
		return false, false, nil
	}
	active, stalePath, staleFile, err := waiterActive(dir, id)
	if err != nil {
		return false, false, err
	}
	if active {
		if err := s.writeHeldResult(dir, id, HeldResult{Outcome: outcome, Reason: reason}); err != nil {
			return false, false, err
		}
		notified = true
	} else if staleFile != nil {
		_ = os.Remove(stalePath)
		Unlock(staleFile)
	}
	msgs = append(msgs[:at], msgs[at+1:]...)
	if err := s.writeHeldFile(peerID, msgs); err != nil {
		return notified, false, err
	}
	return notified, true, nil
}

// TakeHeldResult consumes a waiting command's outcome, closing its waiter
// marker.
func (s *Store) TakeHeldResult(peerID, id string, w *HeldWaiter) (HeldResult, bool, error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return HeldResult{}, false, err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return HeldResult{}, false, err
	}
	defer release()
	res, found, err := s.readHeldResult(dir, id)
	if err != nil || !found {
		return HeldResult{}, false, err
	}
	_ = os.Remove(filepath.Join(dir, "result", id))
	w.Close()
	return res, true, nil
}

func (s *Store) readHeldResult(dir, id string) (HeldResult, bool, error) {
	path := filepath.Join(dir, "result", id)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return HeldResult{}, false, nil
	}
	if err != nil {
		return HeldResult{}, false, err
	}
	var res HeldResult
	if err := json.Unmarshal(data, &res); err != nil {
		return HeldResult{}, false, fmt.Errorf("held result %s: %w", id, err)
	}
	return res, true, nil
}

// GiveUpHeldWait ends a waiting command's wait. If the outcome arrived it is
// returned; otherwise the command's waiter is closed under the queue lock so a
// later refusal goes to the sender as an undeliverable notice.
func (s *Store) GiveUpHeldWait(peerID, id string, w *HeldWaiter) (HeldWaitReport, error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return HeldWaitReport{}, err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return HeldWaitReport{}, err
	}
	defer release()
	res, found, err := s.readHeldResult(dir, id)
	if err != nil {
		return HeldWaitReport{}, err
	}
	if found {
		_ = os.Remove(filepath.Join(dir, "result", id))
		w.Close()
		return HeldWaitReport{Result: res, HasResult: true}, nil
	}
	msgs, err := s.readHeldLocked(peerID, dir)
	if err != nil {
		return HeldWaitReport{}, err
	}
	report := HeldWaitReport{}
	if len(msgs) > 0 {
		report.HeadLastError = msgs[0].LastError
	}
	for _, m := range msgs {
		if m.Envelope.ID == id {
			report.OwnPresent = true
			report.OwnLastError = m.LastError
			break
		}
	}
	w.Close()
	return report, nil
}

// DropHeldForPeer removes a Peer's whole held queue, damaged entries included,
// and returns the readable messages it held so their senders can be told.
func (s *Store) DropHeldForPeer(peerID string) ([]HeldMessage, error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, err
	}
	release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return nil, err
	}
	msgs, err := s.readHeldLocked(peerID, dir)
	if err != nil {
		release()
		return nil, err
	}
	release()
	base := filepath.Join(s.root, heldDirName)
	if filepath.Dir(dir) != base {
		return msgs, fmt.Errorf("held queue %q is not inside %q", dir, base)
	}
	if err := os.RemoveAll(dir); err != nil {
		return msgs, err
	}
	return msgs, nil
}
