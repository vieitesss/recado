package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
)

// MessageIDs returns every message id it can confirm in any mailbox, a gone
// agent's included, and the file that holds it. What cannot be read of a
// mailbox is passed to damaged, and the rest is still read. It never waits for
// a mailbox lock a writer holds; see MessageIDsWithLocked for that case.
func (s *Store) MessageIDs(damaged func(error)) (map[string]string, error) {
	ids, _, err := s.MessageIDsWithLocked(damaged)
	return ids, err
}

// MessageIDsWithLocked is MessageIDs, also returning the mailboxes whose lock a
// writer held while they were read. A locked mailbox is read without its lock
// and its last complete line is left out, because the writer may not have
// synced that line yet and may remove it. Those mailboxes are returned in
// locked, so a caller looking for one id can confirm a hit with
// MailboxContainsContext or absorb them later with MailboxIDsContext, without
// waiting on unrelated mailboxes. Callers must not already hold a mailbox's
// lock.
func (s *Store) MessageIDsWithLocked(damaged func(error)) (ids map[string]string, locked []string, err error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "mail"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	ids = map[string]string{}
	for _, e := range entries {
		if !e.IsDir() || !addr.ValidID(e.Name()) {
			continue
		}
		wasLocked, err := s.mailboxIDs(e.Name(), ids)
		if wasLocked {
			locked = append(locked, e.Name())
		}
		if err != nil {
			damaged(err)
		}
	}
	return ids, locked, nil
}

// MailboxHolds reports whether agent id's mailbox has the message msgID, as far
// as the mailbox can be read. It waits for the mailbox's shared lock when the
// id is present, and returns false if the wait is interrupted by an error.
func (s *Store) MailboxHolds(id, msgID string) bool {
	ok, err := s.MailboxContainsContext(context.Background(), id, msgID)
	return err == nil && ok
}

// MailboxContainsContext reports whether agent id's mailbox has the message
// msgID. It uses MailboxIDsContext without collecting ids: a locked mailbox
// that does not show msgID does not delay it, and once the id is present it
// waits for the mailbox's shared lock until ctx ends, so a writer's unsynced
// line counts only if the writer keeps it. Callers must not already hold that
// mailbox's lock.
func (s *Store) MailboxContainsContext(ctx context.Context, id, msgID string) (bool, error) {
	contains, _, err := s.MailboxIDsContext(ctx, id, msgID, map[string]string{}, nil)
	return contains, err
}

// readMailboxContext reads agent id's mailbox read-only and gives the file's
// path and contents to scan under its shared lock. When a writer holds the
// lock, it first reads the unlocked contents and calls want on them; only then
// does it wait for the shared lock, until ctx ends. It reports whether scan
// ran.
func (s *Store) readMailboxContext(ctx context.Context, id string, want func([]byte) bool, scan func(path string, data []byte)) (read bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path := s.MailboxPath(id)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	free, err := tryLockShared(f)
	if err != nil {
		return false, fmt.Errorf("lock %s: %w", path, err)
	}
	if free {
		defer Unlock(f)
	} else {
		data, err := io.ReadAll(f)
		if err != nil {
			return false, err
		}
		if !want(data) {
			return false, nil
		}
		if err := lockSharedContext(ctx, f, path); err != nil {
			return false, err
		}
		defer Unlock(f)
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false, err
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return false, err
	}
	scan(path, data)
	return true, nil
}

// MailboxIDsContext adds the ids in agent id's mailbox to ids once its lock is
// free. A writer-held mailbox is not read or waited on unless it appears to
// hold msgID; then it waits for the shared lock until ctx ends, so an unsynced
// line counts only if the writer keeps it. It reports whether msgID is present
// and whether the mailbox was read under its lock. Callers must not already
// hold that mailbox's lock.
func (s *Store) MailboxIDsContext(ctx context.Context, id, msgID string, ids map[string]string, damaged func(error)) (contains, read bool, err error) {
	read, err = s.readMailboxContext(ctx, id,
		func(data []byte) bool { return msgID != "" && mailboxHasID(data, msgID) },
		func(path string, data []byte) {
			bad := 0
			for message := range mailboxLines(data) {
				if !message.ok {
					bad++
					continue
				}
				ids[message.id] = path
				if message.id == msgID {
					contains = true
				}
			}
			if bad > 0 && damaged != nil {
				damaged(fmt.Errorf("%s: %d unreadable lines", path, bad))
			}
		})
	if err != nil {
		return false, false, err
	}
	return contains, read, nil
}

// MailboxSenderContext returns the sender of the message msgID stored in agent
// id's mailbox, reading only the mailbox and skipping lines it cannot read. It
// waits for the mailbox's shared lock, until ctx ends, only when msgID appears.
// Callers must not already hold that mailbox's lock.
func (s *Store) MailboxSenderContext(ctx context.Context, id, msgID string) (addr.Address, bool, error) {
	var from addr.Address
	var found bool
	_, err := s.readMailboxContext(ctx, id,
		func(data []byte) bool { return msgID != "" && mailboxHasID(data, msgID) },
		func(_ string, data []byte) {
			for line := range mailboxRawLines(data) {
				var message struct {
					ID   string `json:"id"`
					From string `json:"from"`
				}
				if json.Unmarshal(line, &message) != nil || message.ID != msgID {
					continue
				}
				parsed, err := addr.Parse(message.From)
				if err != nil {
					continue
				}
				from, found = parsed, true
				return
			}
		})
	if err != nil {
		return addr.Address{}, false, err
	}
	return from, found, nil
}

func lockSharedContext(ctx context.Context, f *os.File, path string) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case err == syscall.EINTR:
			continue
		case err == syscall.EWOULDBLOCK || err == syscall.EAGAIN:
		default:
			return fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func mailboxHasID(data []byte, msgID string) bool {
	for message := range mailboxLines(data) {
		if message.ok && message.id == msgID {
			return true
		}
	}
	return false
}

type mailboxLine struct {
	id string
	ok bool
}

// mailboxRawLines yields each complete non-blank line of a mailbox file,
// leaving out a trailing partial line.
func mailboxRawLines(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for {
			line, rest, whole := bytes.Cut(data, []byte("\n"))
			if !whole {
				return
			}
			data = rest
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if !yield(line) {
				return
			}
		}
	}
}

// mailboxLines yields each complete non-blank line's message id, marking a
// line unreadable when it is not a message with an id. A trailing partial line
// is left out.
func mailboxLines(data []byte) iter.Seq[mailboxLine] {
	return func(yield func(mailboxLine) bool) {
		for line := range mailboxRawLines(data) {
			var message struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(line, &message) != nil || message.ID == "" {
				if !yield(mailboxLine{}) {
					return
				}
				continue
			}
			if !yield(mailboxLine{id: message.ID, ok: true}) {
				return
			}
		}
	}
}

// mailboxIDs adds the ids in agent id's mailbox to ids, and creates nothing.
// It says whether a writer held the mailbox's lock: without the lock it reads
// the whole file, except the last complete line, whose writer may not have
// synced it yet or may remove it if that sync fails. Callers must not already
// hold that mailbox's lock.
func (s *Store) mailboxIDs(id string, ids map[string]string) (bool, error) {
	path := s.MailboxPath(id)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	held, err := tryLockShared(f)
	if err != nil {
		f.Close()
		return false, fmt.Errorf("lock %s: %w", path, err)
	}
	locked := !held
	if held {
		defer Unlock(f)
	} else {
		defer f.Close()
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return locked, err
	}
	var parsed []mailboxLine
	for message := range mailboxLines(data) {
		parsed = append(parsed, message)
	}
	if locked && len(parsed) > 0 {
		parsed = parsed[:len(parsed)-1]
	}
	bad := 0
	for _, line := range parsed {
		if !line.ok {
			bad++
			continue
		}
		ids[line.id] = path
	}
	if bad > 0 {
		return locked, fmt.Errorf("%s: %d unreadable lines", path, bad)
	}
	return locked, nil
}

func tryLockShared(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case err == syscall.EINTR:
			continue
		case err == syscall.EWOULDBLOCK || err == syscall.EAGAIN:
			return false, nil
		default:
			return false, err
		}
	}
}
