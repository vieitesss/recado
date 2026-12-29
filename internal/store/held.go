package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
	HeldDropped HeldOutcome = "dropped"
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

type heldAttemptDisk struct {
	LastError   string `json:"last_error,omitempty"`
	LastErrorAt string `json:"last_error_at,omitempty"`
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

// HeldRead, when set, is told each held message file as it is read. Only tests
// set it.
var HeldRead func(path string)

const (
	heldDirName       = "held"
	heldQueueDirName  = "queue"
	heldAttemptsDir   = "attempts"
	heldDamagedDir    = "damaged"
	heldWaitingDir    = "waiting"
	heldResultDir     = "result"
	heldEntrySeqWidth = 20
)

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

func heldEntryName(seq uint64, id string) string {
	return fmt.Sprintf("%0*d-%s", heldEntrySeqWidth, seq, id)
}

func parseHeldEntryName(name string) (seq uint64, id string, ok bool) {
	if len(name) <= heldEntrySeqWidth || name[heldEntrySeqWidth] != '-' {
		return 0, "", false
	}
	for i := 0; i < heldEntrySeqWidth; i++ {
		if name[i] < '0' || name[i] > '9' {
			return 0, "", false
		}
	}
	n, err := strconv.ParseUint(name[:heldEntrySeqWidth], 10, 64)
	if err != nil {
		return 0, "", false
	}
	id = name[heldEntrySeqWidth+1:]
	if !validHeldName(id) {
		return 0, "", false
	}
	return n, id, true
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

func (s *Store) lockHeldQueue(peerID string) (string, func(), error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return "", nil, err
	}
	f, err := LockFile(filepath.Join(dir, "queue.lock"), os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return "", nil, err
	}
	return dir, func() { Unlock(f) }, nil
}

// TryLockHeldSender takes the lock that allows only one process to send to a
// Peer, or to drop its held messages, at a time. ok is false when another
// process holds it.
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
	waitDir := filepath.Join(dir, heldWaitingDir)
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
	path := filepath.Join(dir, heldWaitingDir, id)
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
		Envelope:  json.RawMessage(strings.TrimSuffix(string(line), "\n")),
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

func decodeHeldMessage(peerID string, data []byte) (HeldMessage, error) {
	var d heldDisk
	if err := json.Unmarshal(data, &d); err != nil {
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

func (s *Store) heldAttemptPath(dir, name string) string {
	return filepath.Join(dir, heldAttemptsDir, name)
}

func (s *Store) readHeldAttempt(dir, name string) (string, time.Time) {
	data, err := os.ReadFile(s.heldAttemptPath(dir, name))
	if err != nil {
		return "", time.Time{}
	}
	var d heldAttemptDisk
	if err := json.Unmarshal(data, &d); err != nil {
		return "", time.Time{}
	}
	var at time.Time
	if d.LastErrorAt != "" {
		at, _ = time.Parse(time.RFC3339Nano, d.LastErrorAt)
	}
	return d.LastError, at
}

func (s *Store) writeHeldAttempt(dir, name, reason string, now time.Time) error {
	attDir := filepath.Join(dir, heldAttemptsDir)
	if err := ensureDir(attDir); err != nil {
		return err
	}
	d := heldAttemptDisk{LastError: reason, LastErrorAt: now.UTC().Format(time.RFC3339Nano)}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := s.heldAttemptPath(dir, name)
	pending, err := atomicfile.PrepareWithSync(path, data, FileMode, s.fsync)
	if err != nil {
		return err
	}
	defer pending.Discard()
	return pending.Commit()
}

// setAsideHeldFile renames a damaged queue entry into the damaged folder. If
// the rename fails the entry stays in the queue.
func (s *Store) setAsideHeldFile(dir, name string) error {
	damagedDir := filepath.Join(dir, heldDamagedDir)
	if err := ensureDir(damagedDir); err != nil {
		return err
	}
	target := filepath.Join(damagedDir, name)
	for n := 1; ; n++ {
		_, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		target = filepath.Join(damagedDir, fmt.Sprintf("%s.%d", name, n))
	}
	src := filepath.Join(dir, heldQueueDirName, name)
	if err := os.Rename(src, target); err != nil {
		return err
	}
	_ = os.Remove(s.heldAttemptPath(dir, name))
	_ = s.syncDirs(target)
	return nil
}

func (s *Store) warnHeld(format string, args ...any) {
	if s.Warn != nil {
		fmt.Fprintf(s.Warn, format, args...)
	}
}

func (s *Store) cleanupHeldOutcomesLocked(dir string) {
	resDir := filepath.Join(dir, heldResultDir)
	entries, err := os.ReadDir(resDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		if strings.HasPrefix(name, ".") {
			_ = os.Remove(filepath.Join(resDir, name))
			continue
		}
		active, stalePath, staleFile, err := waiterActive(dir, name)
		if err != nil {
			continue
		}
		if staleFile != nil {
			_ = os.Remove(stalePath)
			Unlock(staleFile)
		}
		if !active {
			_ = os.Remove(filepath.Join(resDir, name))
		}
	}
}

func (s *Store) heldEntryNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, heldQueueDirName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		names = append(names, e.Name())
	}
	return names, nil
}

func (s *Store) findHeldEntryName(dir, id string) (string, bool, error) {
	names, err := s.heldEntryNames(dir)
	if err != nil {
		return "", false, err
	}
	for _, name := range names {
		_, entryID, ok := parseHeldEntryName(name)
		if ok && entryID == id {
			return name, true, nil
		}
	}
	return "", false, nil
}

// readHeldEntry reads one queue entry while the caller holds the queue's lock.
// A damaged entry is set aside by renaming and reported. ok says that m is the
// entry's message; err, that the entry gave none and is still in the queue.
func (s *Store) readHeldEntry(peerID, dir, name string) (m HeldMessage, ok bool, err error) {
	var cause error
	if _, _, valid := parseHeldEntryName(name); !valid {
		cause = errors.New("invalid entry name")
	} else {
		entryPath := filepath.Join(dir, heldQueueDirName, name)
		if HeldRead != nil {
			HeldRead(entryPath)
		}
		data, readErr := os.ReadFile(entryPath)
		if errors.Is(readErr, os.ErrNotExist) {
			return HeldMessage{}, false, nil
		}
		if readErr != nil {
			s.warnHeld("warning: held/%s/queue/%s: could not read entry: %v\n", peerID, name, readErr)
			return HeldMessage{}, false, readErr
		}
		m, cause = decodeHeldMessage(peerID, data)
	}
	if cause != nil {
		if renameErr := s.setAsideHeldFile(dir, name); renameErr != nil {
			s.warnHeld("warning: held/%s/queue/%s: damaged entry could not be set aside: %v: %v; entry left in queue\n", peerID, name, cause, renameErr)
			return HeldMessage{}, false, renameErr
		}
		s.warnHeld("warning: held/%s/queue/%s: damaged entry set aside: %v\n", peerID, name, cause)
		return HeldMessage{}, false, nil
	}
	lastError, lastAt := s.readHeldAttempt(dir, name)
	if lastError != "" || !lastAt.IsZero() {
		m.LastError = lastError
		m.LastErrorAt = lastAt
	}
	return m, true, nil
}

// sortedHeldNames lists the queue's entries, oldest first, without reading any.
func (s *Store) sortedHeldNames(dir string) ([]string, error) {
	names, err := s.heldEntryNames(dir)
	sort.Strings(names)
	return names, err
}

// readHeldLocked reads the whole queue while the caller holds its lock.
func (s *Store) readHeldLocked(peerID, dir string) ([]HeldMessage, error) {
	s.cleanupHeldOutcomesLocked(dir)
	names, err := s.sortedHeldNames(dir)
	if err != nil {
		return nil, err
	}
	var msgs []HeldMessage
	for _, name := range names {
		if m, ok, _ := s.readHeldEntry(peerID, dir, name); ok {
			msgs = append(msgs, m)
		}
	}
	return msgs, nil
}

// NextHeld returns the oldest message held for a Peer, reading no other, and
// whether ownID is still in the queue. head is nil when none can be read. An
// entry that gives no message is added to skip, so it is not tried again.
func (s *Store) NextHeld(peerID, ownID string, skip map[string]bool) (head *HeldMessage, ownPresent bool, err error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return nil, false, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	names, err := s.sortedHeldNames(dir)
	if err != nil {
		return nil, false, err
	}
	for _, name := range names {
		if skip[name] {
			continue
		}
		if m, ok, _ := s.readHeldEntry(peerID, dir, name); ok {
			head = &m
			break
		}
		skip[name] = true
	}
	_, ownPresent, err = s.findHeldEntryName(dir, ownID)
	return head, ownPresent, err
}

// HeldForPeer returns the messages held for a Peer, oldest first.
func (s *Store) HeldForPeer(peerID string) ([]HeldMessage, error) {
	dir, release, err := s.lockHeldQueue(peerID)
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
// before it returns, in a file of its own that is never rewritten.
func (s *Store) EnqueueHeld(peerID string, env envelope.Envelope, now time.Time) error {
	return s.EnqueueHeldIf(peerID, env, now, nil)
}

// EnqueueHeldIf is EnqueueHeld when check, run under the queue's lock, returns
// nil; else it saves nothing and returns what check did.
func (s *Store) EnqueueHeldIf(peerID string, env envelope.Envelope, now time.Time, check func() error) error {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return err
	}
	defer release()
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	s.cleanupHeldOutcomesLocked(dir)
	names, err := s.heldEntryNames(dir)
	if err != nil {
		return err
	}
	var maxSeq uint64
	for _, name := range names {
		seq, id, ok := parseHeldEntryName(name)
		if !ok {
			continue
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		if id == env.ID {
			return nil
		}
	}
	queueDir := filepath.Join(dir, heldQueueDirName)
	if err := ensureDir(queueDir); err != nil {
		return err
	}
	name := heldEntryName(maxSeq+1, env.ID)
	data, err := encodeHeldMessage(HeldMessage{PeerID: peerID, Envelope: env, HeldAt: now.UTC()})
	if err != nil {
		return err
	}
	path := filepath.Join(queueDir, name)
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

// UpdateHeldError records the time and last error of a held message that
// could not be sent yet, apart from the message file.
func (s *Store) UpdateHeldError(peerID, id, reason string, now time.Time) error {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	name, found, err := s.findHeldEntryName(dir, id)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return s.writeHeldAttempt(dir, name, reason, now)
}

func (s *Store) writeHeldResult(dir, id string, res HeldResult) error {
	resDir := filepath.Join(dir, heldResultDir)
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
	return s.ResolveHeldNotify(peerID, id, outcome, reason, nil)
}

// ResolveHeldNotify removes id after calling notify first when no send command
// is waiting for it, so telling a sender never depends on the removal having
// survived. notify runs with the queue unlocked: it may wait on an agent. If the
// removal fails the message stays in the queue.
func (s *Store) ResolveHeldNotify(peerID, id string, outcome HeldOutcome, reason string, notify func()) (notified, found bool, err error) {
	for {
		notified, found, tell, err := s.resolveHeld(peerID, id, outcome, reason, notify != nil)
		if !tell {
			return notified, found, err
		}
		notify()
		notify = nil
	}
}

// resolveHeld is one pass of ResolveHeldNotify under the queue lock. With
// untold, a message no command waits for is left in place and tell says to
// notify its sender first.
func (s *Store) resolveHeld(peerID, id string, outcome HeldOutcome, reason string, untold bool) (notified, found, tell bool, err error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return false, false, false, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	name, found, err := s.findHeldEntryName(dir, id)
	if err != nil {
		return false, false, false, err
	}
	if !found {
		return false, false, false, nil
	}
	return s.removeHeldLocked(dir, name, id, outcome, reason, untold)
}

// removeHeldLocked is resolveHeld for an entry known to be in the queue.
func (s *Store) removeHeldLocked(dir, name, id string, outcome HeldOutcome, reason string, untold bool) (notified, found, tell bool, err error) {
	active, stalePath, staleFile, err := waiterActive(dir, id)
	if err != nil {
		return false, false, false, err
	}
	if active {
		if err := s.writeHeldResult(dir, id, HeldResult{Outcome: outcome, Reason: reason}); err != nil {
			return false, false, false, err
		}
		notified = true
	} else {
		if staleFile != nil {
			_ = os.Remove(stalePath)
			Unlock(staleFile)
		}
		if untold {
			return false, true, true, nil
		}
	}
	entryPath := filepath.Join(dir, heldQueueDirName, name)
	if err := os.Remove(entryPath); err != nil {
		if active && outcome == HeldDropped {
			// It stays held, so its command must not hear that it was dropped.
			_ = os.Remove(filepath.Join(dir, heldResultDir, id))
		}
		if errors.Is(err, os.ErrNotExist) {
			return notified, false, false, nil
		}
		return notified, false, false, err
	}
	_ = os.Remove(s.heldAttemptPath(dir, name))
	_ = s.syncDirs(entryPath)
	return notified, true, false, nil
}

// EmptyHeld hands move every message held for a Peer, oldest first, and removes
// them once it returns nil, telling a waiting command each was stored. The queue
// stays locked meanwhile, so none comes in between. It returns how many it
// removed.
func (s *Store) EmptyHeld(peerID string, move func([]HeldMessage) error) (int, error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return 0, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	names, err := s.sortedHeldNames(dir)
	if err != nil {
		return 0, err
	}
	var msgs []HeldMessage
	var kept []string
	for _, name := range names {
		m, ok, err := s.readHeldEntry(peerID, dir, name)
		if err != nil {
			return 0, err
		}
		if ok {
			msgs, kept = append(msgs, m), append(kept, name)
		}
	}
	if err := move(msgs); err != nil {
		return 0, err
	}
	for i, m := range msgs {
		if _, _, _, err := s.removeHeldLocked(dir, kept[i], m.Envelope.ID, HeldStored, "", false); err != nil {
			return i, err
		}
	}
	return len(msgs), nil
}

// TakeHeldResult consumes a waiting command's outcome, closing its waiter
// marker.
func (s *Store) TakeHeldResult(peerID, id string, w *HeldWaiter) (HeldResult, bool, error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return HeldResult{}, false, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	res, found, err := s.readHeldResult(dir, id)
	if err != nil || !found {
		return HeldResult{}, false, err
	}
	_ = os.Remove(filepath.Join(dir, heldResultDir, id))
	w.Close()
	return res, true, nil
}

func (s *Store) readHeldResult(dir, id string) (HeldResult, bool, error) {
	path := filepath.Join(dir, heldResultDir, id)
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
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return HeldWaitReport{}, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	res, found, err := s.readHeldResult(dir, id)
	if err != nil {
		return HeldWaitReport{}, err
	}
	if found {
		_ = os.Remove(filepath.Join(dir, heldResultDir, id))
		w.Close()
		return HeldWaitReport{Result: res, HasResult: true}, nil
	}
	names, err := s.sortedHeldNames(dir)
	if err != nil {
		return HeldWaitReport{}, err
	}
	report := HeldWaitReport{}
	for i, name := range names {
		_, entryID, ok := parseHeldEntryName(name)
		if i == 0 {
			report.HeadLastError, _ = s.readHeldAttempt(dir, name)
		}
		if ok && entryID == id {
			report.OwnPresent = true
			report.OwnLastError, _ = s.readHeldAttempt(dir, name)
		}
	}
	w.Close()
	return report, nil
}

// DropHeldForPeer drops the messages held for a Peer, oldest first, one at a
// time: a waiting command gets a dropped outcome, any other sender is told by
// tell, and only then is the message removed. Killed at any point, a message is
// still held or its sender has been told. A message saved while it runs stays
// held. A damaged entry is set aside and kept; err says that some entry could
// not be dropped.
func (s *Store) DropHeldForPeer(peerID string, tell func(envelope.Envelope)) (dropped int, err error) {
	names, err := s.heldNames(peerID)
	if err != nil {
		return 0, err
	}
	var firstErr error
	for _, name := range names {
		m, ok, err := s.readHeld(peerID, name)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if !ok {
			continue
		}
		_, found, err := s.ResolveHeldNotify(peerID, m.Envelope.ID, HeldDropped, "", func() { tell(m.Envelope) })
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if found {
			dropped++
		}
	}
	return dropped, firstErr
}

func (s *Store) heldNames(peerID string) ([]string, error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return nil, err
	}
	defer release()
	s.cleanupHeldOutcomesLocked(dir)
	return s.sortedHeldNames(dir)
}

func (s *Store) readHeld(peerID, name string) (HeldMessage, bool, error) {
	dir, release, err := s.lockHeldQueue(peerID)
	if err != nil {
		return HeldMessage{}, false, err
	}
	defer release()
	return s.readHeldEntry(peerID, dir, name)
}
