package store

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// The registry's two directories. The entry of a gone agent is moved, the same
// file, from the active one to the archive, so that listing does not pay for it.
const (
	activeDir  = "agents"
	archiveDir = "agents/gone"
)

// One ArchiveGone moves at most archiveLimit entries and tries at most
// archiveAttempts, so that a session start stays quick with a large registry,
// also one whose entries cannot move. A move costs about 90µs on a Raspberry
// Pi 5.
const (
	archiveLimit    = 1000
	archiveAttempts = 1200
)

func (s *Store) entryPath(dir, id string) string {
	return filepath.Join(s.root, filepath.FromSlash(dir), id+".json")
}

// lockRegistry takes how's flock on the active directory itself. Archiving
// holds it exclusively while it moves an entry; writing an entry, and a reader
// that must look in both directories, share it.
func (s *Store) lockRegistry(how int) (release func(), err error) {
	dir, err := os.Open(filepath.Join(s.root, activeDir))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), how); err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("lock %s: %w", dir.Name(), err)
	}
	return func() { Unlock(dir) }, nil
}

// ArchiveGone moves the entries of gone agents, other than keepID's, to the
// archive, as far as its bounds go: later calls take the rest. An agent whose
// delivery lock is taken is left for a later call, and so is every entry while
// the registry is being written. A damaged entry stays where it is. Mailboxes
// are not touched.
func (s *Store) ArchiveGone(keepID string) error {
	ids, err := s.entryIDs(nil)
	if err != nil {
		return err
	}
	var failed error
	moves, attempts := 0, 0
	// Starting anywhere keeps entries that cannot move from holding the same
	// others out of reach every time.
	first := rand.IntN(len(ids) + 1)
	for _, id := range slices.Concat(ids[first:], ids[:first]) {
		if moves == archiveLimit || attempts == archiveAttempts {
			break
		}
		if id == keepID || !s.goneAndActive(id) {
			continue
		}
		attempts++
		moved, err := s.archive(id)
		if moved {
			moves++
		}
		if err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func (s *Store) goneAndActive(id string) bool {
	a, err := s.readEntry(activeDir, id)
	return err == nil && a.samePIDNamespace() && !a.Live()
}

// archive moves id's entry if, with its delivery lock held, it is still gone.
// It never waits for a lock, and reports whether it moved the entry.
func (s *Store) archive(id string) (moved bool, err error) {
	release, err := s.lockDelivery(id, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	still, err := s.lockRegistry(syscall.LOCK_EX | syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer still()
	// Lookup would take the registry lock again, so read the file itself.
	if !s.goneAndActive(id) {
		return false, nil
	}
	if err := ensureDir(filepath.Join(s.root, filepath.FromSlash(archiveDir))); err != nil {
		return false, err
	}
	err = os.Rename(s.entryPath(activeDir, id), s.entryPath(archiveDir, id))
	return err == nil, err
}
