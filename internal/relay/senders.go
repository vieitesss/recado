package relay

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/store"
)

// lockSenders takes the lock of the senders file at path, which holds the
// Senders of one Machine. Pruning replaces that file, so a lock that turns out
// to be on a replaced one is taken again.
func lockSenders(path string) (*os.File, error) {
	for {
		f, err := store.LockFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, syscall.LOCK_EX)
		if err != nil {
			return nil, err
		}
		locked, err := f.Stat()
		if err == nil {
			var current os.FileInfo
			current, err = os.Stat(path)
			if err == nil && os.SameFile(locked, current) {
				return f, nil
			}
		}
		store.Unlock(f)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
}

// pruneSenders drops from the senders file at path the lines that are not a
// valid Sender id, and the ids of agents that are unknown or archived. The
// caller holds the lock of f, that file. One rename replaces it, so a kill or
// a full disk leaves the old file or the new one.
func pruneSenders(f *os.File, path string, st *store.Store) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	var kept strings.Builder
	for line := range strings.SplitAfterSeq(string(data), "\n") {
		id, whole := strings.CutSuffix(line, "\n")
		id = strings.TrimSuffix(id, "\r")
		if !addr.ValidID(id) {
			continue
		}
		// A valid unterminated tail cannot be told to be a Sender to drop.
		if !whole {
			kept.WriteString(line)
			continue
		}
		if unarchived, err := st.Unarchived(id); err == nil && !unarchived {
			continue
		}
		kept.WriteString(line)
	}
	if kept.Len() == len(data) {
		return nil
	}
	return atomicfile.Write(path, []byte(kept.String()), store.FileMode)
}
