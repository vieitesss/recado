// Package store owns recado's on-disk state: the agent registry and the
// mailboxes. Every mailbox write happens under an flock on its inbox file, so
// concurrent senders never interleave a message or deliver one twice.
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
)

// Modes recado creates its state with.
const (
	DirMode  os.FileMode = 0o700
	FileMode os.FileMode = 0o600
)

// mailboxFile is the file in an agent's mail directory that holds its messages.
const mailboxFile = "inbox.jsonl"

// MessageState is where a message is in its delivery path: stored until
// someone claims it for push or drain (queued), and read once its harness
// reports the turn started.
type MessageState string

const (
	StateStored MessageState = "stored"
	StateQueued MessageState = "queued"
	StateRead   MessageState = "read"
)

// Valid reports whether s is a state recado records.
func (s MessageState) Valid() bool {
	switch s {
	case StateStored, StateQueued, StateRead:
		return true
	}
	return false
}

// Errors callers map to exit code 2: the address or id they named does not
// exist or is not enough to identify one message.
var (
	ErrUnknownAgent = errors.New("unknown agent")
	ErrUnknownID    = errors.New("no such message")
	ErrAmbiguousID  = errors.New("ambiguous message id")
)

// ErrMailboxBusy says ReadOnlyMailbox found another process holding the lock.
var ErrMailboxBusy = errors.New("mailbox busy")

// Store is a recado state directory.
type Store struct {
	root  string
	write func(f *os.File, data []byte) (int, error)
	// Fsync, when set, syncs a file or directory in place of its Sync. Only
	// tests set it, to see what is synced and when, and to fail a sync.
	Fsync func(*os.File) error
	// parsed, when set, is told each mailbox file as it is read and parsed.
	parsed func(path string)
	// entryRead, when set, is told each registry entry file as it is read.
	entryRead func(path string)
	// Warn, when set, receives one line for each damaged outbox record skipped.
	Warn        io.Writer
	outboxCache outboxIDCache
	outboxRead  func()
	outboxBytes func(int64)
	// now, when set, is the clock the outbox id cache compares mtimes against.
	now func() time.Time
}

// DefaultRoot is ${RECADO_STATE_DIR}, else
// ${XDG_STATE_HOME:-~/.local/state}/recado.
func DefaultRoot() (string, error) {
	return DefaultRootFromEnv(os.Getenv)
}

// DefaultRootFromEnv is DefaultRoot with environment lookups from getenv.
func DefaultRootFromEnv(getenv func(string) string) (string, error) {
	if dir := getenv("RECADO_STATE_DIR"); dir != "" {
		return dir, nil
	}
	if xdg := getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "recado"), nil
	}
	home := getenv("HOME")
	if home == "" {
		return "", errors.New("$HOME is not defined")
	}
	return filepath.Join(home, ".local", "state", "recado"), nil
}

// Open returns the store rooted at root, creating it if needed and enforcing
// the 0700 directory mode recado promises.
func Open(root string) (*Store, error) {
	if err := ensureDirSynced(root); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

// At returns the store rooted at root without creating it or changing its mode.
func At(root string) *Store { return &Store{root: root} }

func ensureDir(path string) error {
	if err := os.MkdirAll(path, DirMode); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() == DirMode {
		return nil
	}
	return os.Chmod(path, DirMode)
}

// ensureDirSynced makes path and syncs the parent of each directory it had to
// create, so a new account's state path survives a crash before its first
// append.
func ensureDirSynced(path string) error {
	return ensureDirSyncedWith(path, syncDirEntry)
}

func ensureDirSyncedWith(path string, sync func(string) error) error {
	var created []string
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil || !errors.Is(err, os.ErrNotExist) {
			break
		}
		created = append(created, dir)
		if next := filepath.Dir(dir); next == dir {
			break
		}
	}
	if err := os.MkdirAll(path, DirMode); err != nil {
		return err
	}
	// created runs bottom-up; sync each parent top-down.
	for i := len(created) - 1; i >= 0; i-- {
		if err := sync(filepath.Dir(created[i])); err != nil && !cannotSync(err) {
			return err
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() == DirMode {
		return nil
	}
	return os.Chmod(path, DirMode)
}

var syncDirEntry = func(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Root is the state directory used by this store.
func (s *Store) Root() string { return s.root }

// Message is one stored envelope, its current state, and the short id it has
// in its mailbox.
type Message struct {
	Envelope envelope.Envelope
	State    MessageState
	Short    string // the shortest suffix that names it in this mailbox
	// claimed marks a queued message whose receipt only claims it for a
	// delivery, not one already handed to the harness.
	claimed bool
}

// Appended is what Append found in the mailbox it stored into.
type Appended struct {
	Message       Message   // the message under the envelope's id
	Existed       bool      // the id was already in the mailbox; nothing was appended
	Claimed       []Message // the messages the claim marked queued, in append order
	ClaimRecorded bool      // a claim was asked for and did not fail, even one with nothing to write
}

// Append stores env in agent id's mailbox, under the mailbox lock. Storing an
// envelope whose id is already in the mailbox changes nothing, so a retried
// deliver from the relay cannot deliver the same message twice.
//
// With claim, every stored message is also marked queued under that lock. A
// claim that cannot be written marks none and is not an error: env is stored.
func (s *Store) Append(id string, env envelope.Envelope, claim bool) (Appended, error) {
	line, err := env.Line()
	if err != nil {
		return Appended{}, err
	}
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return Appended{}, err
	}
	defer Unlock(f)
	envs, err := s.readInbox(f)
	if err != nil {
		return Appended{}, err
	}
	at := slices.IndexFunc(envs, func(e envelope.Envelope) bool { return e.ID == env.ID })
	existed := at >= 0
	if existed {
		if err := s.SyncStored(f.Name()); err != nil {
			return Appended{}, err
		}
	} else {
		if err := s.AppendLines(f, line, Synced); err != nil {
			return Appended{}, err
		}
		// What a later read of this line returns.
		written, err := envelope.Decode(line)
		if err != nil {
			return Appended{}, err
		}
		at, envs = len(envs), append(envs, written)
	}
	msgs, err := s.withStates(id, envs)
	if err != nil {
		got := Appended{}
		if len(msgs) == len(envs) {
			got.Message = msgs[at]
			got.Existed = existed
		}
		return got, err
	}
	got := Appended{Message: msgs[at], Existed: existed}
	if !claim {
		return got, nil
	}
	stored := slices.DeleteFunc(slices.Clone(msgs), func(m Message) bool { return m.State != StateStored })
	if s.claim(id, stored, false) != nil {
		return got, nil
	}
	if got.Message.State == StateStored {
		got.Message.State = StateQueued
		got.Message.claimed = true
	}
	got.Claimed, got.ClaimRecorded = stored, true
	return got, nil
}

// Messages returns agent id's mailbox in append order, with each message's
// current state.
func (s *Store) Messages(id string) ([]Message, error) {
	f, err := s.lockMailbox(id, syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	defer Unlock(f)
	return s.messagesLocked(f, id)
}

// ReadOnlyMailbox returns id's mailbox without creating or changing any file
// or mode, and without waiting: if the mailbox lock is held it returns
// ErrMailboxBusy.
func (s *Store) ReadOnlyMailbox(id string) ([]Message, error) {
	if !addr.ValidID(id) {
		return nil, fmt.Errorf("bad agent id %q", id)
	}
	path := s.MailboxPath(id)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrMailboxBusy
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	defer Unlock(f)
	return s.messagesLocked(f, id)
}

// MailboxOptions selects a mailbox view and whether to claim its stored messages.
type MailboxOptions struct {
	// Meta requires every value to match; a missing key matches an empty value.
	Meta map[string]string
	// ExcludeRead omits read messages. StoredOnly omits all non-stored messages.
	// ClaimableOnly omits messages already handed over: it keeps stored messages
	// and queued messages only claimed.
	ExcludeRead   bool
	StoredOnly    bool
	ClaimableOnly bool
	// Claim marks the selected stored messages queued; otherwise this is a peek.
	// HandOver makes a claim a plain queued receipt instead of a claim: the
	// caller takes those messages out of delivery at once.
	Claim    bool
	HandOver bool
}

// Mailbox returns matching messages in append order, with short ids unique in
// the whole mailbox. Claim marks all matching stored messages queued in one
// batch under the mailbox lock; HandOver records them as already handed over
// instead of merely claimed; an unsuccessful claim records none of them.
func (s *Store) Mailbox(id string, opts MailboxOptions) ([]Message, error) {
	how := syscall.LOCK_SH
	if opts.Claim {
		how = syscall.LOCK_EX
	}
	f, err := s.lockMailbox(id, how)
	if err != nil {
		return nil, err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return nil, err
	}
	var selected []Message
	for _, msg := range msgs {
		if (opts.ExcludeRead && msg.State == StateRead) || (opts.StoredOnly && msg.State != StateStored) {
			continue
		}
		if opts.ClaimableOnly && msg.State != StateStored && !(msg.State == StateQueued && msg.claimed) {
			continue
		}
		match := true
		for k, v := range opts.Meta {
			if msg.Envelope.Meta[k] != v {
				match = false
				break
			}
		}
		if match {
			selected = append(selected, msg)
		}
	}
	if opts.Claim {
		if err := s.claim(id, selected, opts.HandOver); err != nil {
			return nil, err
		}
	}
	return selected, nil
}

// claim writes a queued receipt for every stored message of msgs, in one batch,
// and only then marks them queued. The receipt records the claim unless handed
// is set, in which case it is a plain queued receipt already out of delivery.
// The caller holds the mailbox lock.
func (s *Store) claim(id string, msgs []Message, handed bool) error {
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State == StateStored {
			receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: StateQueued, Claimed: !handed, TS: ts})
		}
	}
	if err := s.appendReceipts(id, receipts); err != nil {
		return err
	}
	for i := range msgs {
		if msgs[i].State == StateStored {
			msgs[i].State = StateQueued
			msgs[i].claimed = !handed
		}
	}
	return nil
}

// Resolve finds the one message in agent id's mailbox whose id ends with
// query, which may be a short id or a full ULID.
func (s *Store) Resolve(id, query string) (Message, error) {
	msgs, err := s.Messages(id)
	if err != nil {
		return Message{}, err
	}
	return resolve(msgs, query)
}

// ResolveAny finds the one message in any mailbox whose id ends with query.
// It is what `recado status` uses: the short id send printed belongs to the
// recipient's mailbox, not the sender's.
func (s *Store) ResolveAny(query string) (Message, string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "mail"))
	if errors.Is(err, os.ErrNotExist) {
		return Message{}, "", ErrUnknownID
	}
	if err != nil {
		return Message{}, "", err
	}
	var found []Message
	var mailbox string
	for _, e := range entries {
		if !e.IsDir() || !addr.ValidID(e.Name()) {
			continue
		}
		msg, err := s.Resolve(e.Name(), query)
		switch {
		case err == nil:
			found = append(found, msg)
			mailbox = e.Name()
		case errors.Is(err, ErrUnknownID):
		case errors.Is(err, ErrAmbiguousID):
			return Message{}, "", err
		default:
			return Message{}, "", err
		}
	}
	switch len(found) {
	case 0:
		return Message{}, "", ErrUnknownID
	case 1:
		return found[0], mailbox, nil
	default:
		return Message{}, "", ErrAmbiguousID
	}
}

// Release returns claimed messages to stored, for example after a rejected
// push, so a later drain retries them. Only a queued message moves: one marked
// read since the claim stays read. It reports the state each named message now
// has. One that is not in the mailbox is ErrUnknownID; the others still move.
func (s *Store) Release(id string, msgIDs ...string) (map[string]MessageState, error) {
	if len(msgIDs) == 0 {
		return nil, nil
	}
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return nil, err
	}
	states := make(map[string]MessageState, len(msgs))
	for _, msg := range msgs {
		states[msg.Envelope.ID] = msg.State
	}
	ts := envelope.FormatTime(time.Now())
	now := make(map[string]MessageState, len(msgIDs))
	var receipts []receipt
	var missing error
	for _, msgID := range msgIDs {
		state, ok := states[msgID]
		if !ok {
			missing = fmt.Errorf("%w: %s", ErrUnknownID, msgID)
			continue
		}
		if state == StateQueued {
			state = StateStored
			receipts = append(receipts, receipt{ID: msgID, State: state, TS: ts})
		}
		now[msgID] = state
	}
	if err := s.appendReceipts(id, receipts); err != nil {
		return nil, err
	}
	if missing != nil {
		return nil, missing
	}
	return now, nil
}

// MarkQueuedRead records read for every handed-over queued message and returns
// every message still only claimed to stored: the harness reported the turn
// started without naming the prompt it carried.
func (s *Store) MarkQueuedRead(id string) error {
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State != StateQueued {
			continue
		}
		state := StateRead
		if msg.claimed {
			state = StateStored
		}
		receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: state, TS: ts})
	}
	return s.appendReceipts(id, receipts)
}

// SettleClaim replaces each named message's claim receipt with a plain queued
// one. The caller holds the delivery lock, so no turn boundary can change
// these messages before the settlement lands.
func (s *Store) SettleClaim(id string, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	ts := envelope.FormatTime(time.Now())
	receipts := make([]receipt, len(msgIDs))
	for i, msgID := range msgIDs {
		receipts[i] = receipt{ID: msgID, State: StateQueued, TS: ts}
	}
	return s.appendReceipts(id, receipts)
}

// MarkHandedOver replaces each named message's claimed queued receipt with a
// plain queued one: the message was handed to the harness, not only claimed.
// Messages no longer claimed queued are left alone.
func (s *Store) MarkHandedOver(id string, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(msgIDs))
	for _, msgID := range msgIDs {
		wanted[msgID] = true
	}
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State == StateRead || !wanted[msg.Envelope.ID] {
			continue
		}
		if msg.State == StateQueued && !msg.claimed {
			continue
		}
		receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: StateQueued, TS: ts})
	}
	return s.appendReceipts(id, receipts)
}

// ReleaseQueued returns every queued message to stored: the process they were
// handed to is gone.
func (s *Store) ReleaseQueued(id string) error {
	return s.moveQueued(id, StateStored)
}

// moveQueued records state for every queued message, in one batch.
func (s *Store) moveQueued(id string, state MessageState) error {
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State == StateQueued {
			receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: state, TS: ts})
		}
	}
	return s.appendReceipts(id, receipts)
}

// MarkRead records read for the named queued messages: a Stop response handed
// them to the continuation turn, or the harness reported taking them into a
// run. Other queued messages are left alone.
func (s *Store) MarkRead(id string, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(msgIDs))
	for _, msgID := range msgIDs {
		wanted[msgID] = true
	}
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State != StateQueued || !wanted[msg.Envelope.ID] {
			continue
		}
		receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: StateRead, TS: ts})
	}
	return s.appendReceipts(id, receipts)
}

// MarkStoredRead records read for the named message while it is still stored:
// its recipient saw it outside any delivery. A message a delivery has claimed or
// handed over is left alone, and so is one already read.
func (s *Store) MarkStoredRead(id, msgID string) error {
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	for _, msg := range msgs {
		if msg.Envelope.ID == msgID && msg.State == StateStored {
			return s.appendReceipts(id, []receipt{{ID: msgID, State: StateRead, TS: envelope.FormatTime(time.Now())}})
		}
	}
	return nil
}

// ReconcileQueued records read for every queued message whose rendered text
// the turn prompt contains, and returns the rest to stored so a later drain
// hands them over. A harness whose push cannot confirm admission can leave a
// queued message outside the turn that started; only what the prompt carries
// reached the model.
func (s *Store) ReconcileQueued(id, prompt string) error {
	f, err := s.lockMailbox(id, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	msgs, err := s.messagesLocked(f, id)
	if err != nil {
		return err
	}
	ts := envelope.FormatTime(time.Now())
	var receipts []receipt
	for _, msg := range msgs {
		if msg.State != StateQueued {
			continue
		}
		state := StateStored
		if envelope.Carries(prompt, msg.Envelope, msg.Short) {
			state = StateRead
		}
		receipts = append(receipts, receipt{ID: msg.Envelope.ID, State: state, TS: ts})
	}
	return s.appendReceipts(id, receipts)
}

func resolve(msgs []Message, query string) (Message, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return Message{}, ErrUnknownID
	}
	var found []Message
	for _, m := range msgs {
		if strings.HasSuffix(strings.ToLower(m.Envelope.ID), q) {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return Message{}, ErrUnknownID
	case 1:
		return found[0], nil
	default:
		return Message{}, ErrAmbiguousID
	}
}

func (s *Store) lockMailbox(id string, how int) (*os.File, error) {
	dir, err := s.mailboxDir(id)
	if err != nil {
		return nil, err
	}
	return LockFile(filepath.Join(dir, mailboxFile), os.O_RDWR|os.O_APPEND|os.O_CREATE, how)
}

// LockDelivery takes id's delivery lock: the one lock that covers reading the
// recipient's state, claiming its stored messages and pushing them, so a turn
// boundary cannot interleave with a delivery. The caller must call release.
func (s *Store) LockDelivery(id string) (release func(), err error) {
	return s.lockDelivery(id, syscall.LOCK_EX)
}

func (s *Store) lockDelivery(id string, how int) (release func(), err error) {
	dir, err := s.mailboxDir(id)
	if err != nil {
		return nil, err
	}
	f, err := LockFile(filepath.Join(dir, "delivery.lock"), os.O_RDWR|os.O_CREATE, how)
	if err != nil {
		return nil, err
	}
	return func() { Unlock(f) }, nil
}

// LockFile opens path at FileMode and takes how's flock on it. The caller must Unlock it.
func LockFile(path string, flag, how int) (*os.File, error) {
	f, err := os.OpenFile(path, flag, FileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(FileMode); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return f, nil
}

// HasMailbox reports whether id has a mailbox, without creating one.
func (s *Store) HasMailbox(id string) (bool, error) {
	_, err := os.Stat(filepath.Join(s.root, "mail", id))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) mailboxDir(id string) (string, error) {
	if !addr.ValidID(id) {
		return "", fmt.Errorf("bad agent id %q", id)
	}
	dir := filepath.Join(s.root, "mail", id)
	if err := ensureDir(filepath.Dir(dir)); err != nil {
		return "", err
	}
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// Unlock releases a flock and closes its file.
func Unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func (s *Store) readInbox(f *os.File) ([]envelope.Envelope, error) {
	if s.parsed != nil {
		s.parsed(f.Name())
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = data[:bytes.LastIndexByte(data, '\n')+1]
	}
	var envs []envelope.Envelope
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), len(data)+1)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		env, err := envelope.Decode(sc.Bytes())
		if err != nil {
			return nil, fmt.Errorf("inbox line %d: %w", n, err)
		}
		envs = append(envs, env)
	}
	return envs, sc.Err()
}

type receiptState struct {
	state   MessageState
	claimed bool
}

func (s *Store) states(id string) (map[string]receiptState, error) {
	if s.parsed != nil {
		s.parsed(s.receiptsPath(id))
	}
	data, err := os.ReadFile(s.receiptsPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]receiptState{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = data[:bytes.LastIndexByte(data, '\n')+1]
	}
	states := map[string]receiptState{}
	for n, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r receipt
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, fmt.Errorf("receipts line %d: %w", n+1, err)
		}
		states[r.ID] = receiptState{state: r.State, claimed: r.State == StateQueued && r.Claimed}
	}
	return states, nil
}

type receipt struct {
	ID      string       `json:"id"`
	State   MessageState `json:"state"`
	TS      string       `json:"ts"`
	Claimed bool         `json:"claimed,omitempty"`
}

func (s *Store) appendReceipts(id string, receipts []receipt) error {
	if len(receipts) == 0 {
		return nil
	}
	var data []byte
	for _, r := range receipts {
		if !r.State.Valid() {
			return fmt.Errorf("bad message state %q", r.State)
		}
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		data = append(append(data, line...), '\n')
	}
	f, err := os.OpenFile(s.receiptsPath(id), os.O_RDWR|os.O_APPEND|os.O_CREATE, FileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(FileMode); err != nil {
		return err
	}
	// Not synced: losing a receipt shows a message again, it never loses one.
	return s.AppendLines(f, data, Unsynced)
}

// tailFile is all TrimTail does with a file, so a test can count what it reads.
type tailFile interface {
	io.ReaderAt
	Stat() (os.FileInfo, error)
	Truncate(size int64) error
}

// TrimTail truncates f to its last complete line, so the next append never
// concatenates onto a record a crashed writer left torn. The caller must hold
// the file's corresponding lock exclusively.
func TrimTail(f tailFile) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	end, err := lastLineEnd(f, size)
	if err != nil || end == size {
		return err
	}
	return f.Truncate(end)
}

// tailRead is how much of a file lastLineEnd reads at a time.
const tailRead = 4096

// lastLineEnd is the offset just past the last newline in r's first size bytes,
// or zero when they hold none.
func lastLineEnd(r io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, tailRead)
	for end := size; end > 0; {
		start := max(end-tailRead, 0)
		chunk := buf[:end-start]
		if _, err := r.ReadAt(chunk, start); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

func (s *Store) messagesLocked(f *os.File, id string) ([]Message, error) {
	envs, err := s.readInbox(f)
	if err != nil {
		return nil, err
	}
	return s.withStates(id, envs)
}

// withStates gives each envelope of id's mailbox its current state and short id.
func (s *Store) withStates(id string, envs []envelope.Envelope) ([]Message, error) {
	states, err := s.states(id)
	msgs := make([]Message, len(envs))
	for i, env := range envs {
		rec := receiptState{state: StateStored}
		if err == nil {
			if known, ok := states[env.ID]; ok {
				rec = known
			}
		}
		msgs[i] = Message{Envelope: env, State: rec.state, claimed: rec.claimed}
	}
	counts := make(map[string]int)
	for _, msg := range msgs {
		id := strings.ToLower(msg.Envelope.ID)
		for n := 4; n < len(id); n++ {
			counts[id[len(id)-n:]]++
		}
	}
	for i := range msgs {
		id := strings.ToLower(msgs[i].Envelope.ID)
		msgs[i].Short = id
		for n := 4; n < len(id); n++ {
			suffix := id[len(id)-n:]
			if counts[suffix] == 1 {
				msgs[i].Short = suffix
				break
			}
		}
	}
	return msgs, err
}

// MailboxPath is the file that holds agent id's messages.
func (s *Store) MailboxPath(id string) string {
	return filepath.Join(s.root, "mail", id, mailboxFile)
}

func (s *Store) receiptsPath(id string) string {
	return filepath.Join(s.root, "mail", id, "receipts.jsonl")
}
