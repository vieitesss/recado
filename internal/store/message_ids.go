package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
)

// MessageIDs returns the id of every message in any mailbox, a gone agent's
// included, and the file that holds it. What cannot be read of a mailbox is
// passed to damaged, and the rest is still read.
func (s *Store) MessageIDs(damaged func(error)) (map[string]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "mail"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ids := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() || !addr.ValidID(e.Name()) {
			continue
		}
		if err := s.mailboxIDs(e.Name(), ids); err != nil {
			damaged(err)
		}
	}
	return ids, nil
}

// MailboxHolds reports whether agent id's mailbox has the message msgID, as far
// as the mailbox can be read.
func (s *Store) MailboxHolds(id, msgID string) bool {
	ids := map[string]string{}
	_ = s.mailboxIDs(id, ids)
	return ids[msgID] != ""
}

// mailboxIDs adds the ids in agent id's mailbox to ids, and creates nothing. It
// takes the mailbox's shared lock, so it does not read a whole line whose
// writer has not synced yet: if that sync fails, the writer removes the line
// before releasing the lock. Callers must not already hold that mailbox's lock.
func (s *Store) mailboxIDs(id string, ids map[string]string) error {
	path := s.MailboxPath(id)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		_ = f.Close()
		return fmt.Errorf("lock %s: %w", path, err)
	}
	defer Unlock(f)
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	bad := 0
	for {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		if !whole {
			break
		}
		data = rest
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var message struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(line, &message) != nil || message.ID == "" {
			bad++
			continue
		}
		ids[message.ID] = path
	}
	if bad > 0 {
		return fmt.Errorf("%s: %d unreadable lines", path, bad)
	}
	return nil
}
