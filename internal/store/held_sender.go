package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const heldRemovalLock = "removing.lock"

// HeldQueued returns, for every Peer id with messages in its queue, the name of
// the newest entry. It reads no message and creates nothing.
func (s *Store) HeldQueued() (map[string]string, error) {
	base := filepath.Join(s.root, heldDirName)
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	queued := map[string]string{}
	for _, entry := range entries {
		if !entry.IsDir() || !validHeldName(entry.Name()) {
			continue
		}
		names, err := s.heldEntryNames(filepath.Join(base, entry.Name()))
		if err != nil {
			return nil, err
		}
		if len(names) > 0 {
			queued[entry.Name()] = slices.Max(names)
		}
	}
	return queued, nil
}

// MarkHeldRemoval tells the process sending to a Peer to give up, until release
// or the end of this process.
func (s *Store) MarkHeldRemoval(peerID string) (release func(), err error) {
	dir, err := s.heldPeerDir(peerID)
	if err != nil {
		return nil, err
	}
	f, err := LockFile(filepath.Join(dir, heldRemovalLock), os.O_RDWR|os.O_CREATE, syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	return func() { Unlock(f) }, nil
}

// HeldRemoval reports whether a Peer is marked for removal.
func (s *Store) HeldRemoval(peerID string) bool {
	if !validHeldName(peerID) {
		return false
	}
	f, err := os.Open(filepath.Join(s.root, heldDirName, peerID, heldRemovalLock))
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}
