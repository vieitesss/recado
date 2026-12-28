package relay

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/store"
)

const (
	sendersLockWait = 5 * time.Second
	sendersLockPoll = 25 * time.Millisecond
)

// lockSenders takes the lock of the senders file at path, which holds the
// Senders of one Machine. Pruning replaces that file, so a lock that turns out
// to be on a replaced one is taken again.
func lockSenders(path string) (*os.File, error) {
	return lockSendersWait(path, 0)
}

// lockSendersWait is lockSenders, giving up after wait with an error naming
// path when wait is positive and the lock is still held.
func lockSendersWait(path string, wait time.Duration) (*os.File, error) {
	var deadline time.Time
	if wait > 0 {
		deadline = time.Now().Add(wait)
	}
	for {
		how := syscall.LOCK_EX
		if wait > 0 {
			how |= syscall.LOCK_NB
		}
		f, err := store.LockFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, how)
		if err != nil {
			if wait > 0 && (errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR)) {
				remaining := time.Until(deadline)
				if remaining <= 0 {
					return nil, fmt.Errorf("lock %s: timed out after %s", path, wait)
				}
				if remaining > sendersLockPoll {
					remaining = sendersLockPoll
				}
				time.Sleep(remaining)
				continue
			}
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
