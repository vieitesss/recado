package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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

// MailboxHolds returns the file that holds the message msgID in agent id's
// mailbox, or "" when none does, as far as the mailbox can be read.
func (s *Store) MailboxHolds(id, msgID string) string {
	ids := map[string]string{}
	_ = s.mailboxIDs(id, ids)
	return ids[msgID]
}

// mailboxIDs adds the ids in agent id's mailbox to ids, and creates nothing. It
// takes no lock. A line still being written has no newline yet and is skipped,
// but a whole line can be read before its writer syncs it, and is removed if
// that sync fails. That is safe enough for the Relay, the one reader: the ids it
// looks for come from an Outbox that it alone delivers, one message at a time,
// so no other writer is appending one of them as it reads.
func (s *Store) mailboxIDs(id string, ids map[string]string) error {
	path := filepath.Join(s.root, "mail", id, mailboxFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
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
