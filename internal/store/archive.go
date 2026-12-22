package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// The registry's two directories. The entry of a gone agent is moved, the same
// file, from the active one to the archive, so that listing does not pay for it.
const (
	activeDir  = "agents"
	archiveDir = "agents/gone"
)

// archiveLimit is how many gone entries one ArchiveGone takes on, so that the
// session start that first meets a large registry stays quick. A move costs
// about 90µs on a Raspberry Pi 5.
const archiveLimit = 1000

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
// archive, up to archiveLimit of them: later calls take the rest. An agent whose
// delivery lock is taken is left for a later call, and so is every entry while
// the registry is being written. A damaged entry stays where it is. Mailboxes
// are not touched.
func (s *Store) ArchiveGone(keepID string) error {
	ids, err := s.entryIDs(nil)
	if err != nil {
		return err
	}
	var failed error
	left := archiveLimit
	for _, id := range ids {
		if left == 0 {
			break
		}
		if id == keepID || !s.goneAndActive(id) {
			continue
		}
		left--
		if err := s.archive(id); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func (s *Store) goneAndActive(id string) bool {
	a, err := s.readEntry(activeDir, id)
	return err == nil && !a.Live()
}

// archive moves id's entry if, with its delivery lock held, it is still gone.
// It never waits for a lock.
func (s *Store) archive(id string) error {
	release, err := s.lockDelivery(id, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	still, err := s.lockRegistry(syscall.LOCK_EX | syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	defer still()
	// Lookup would take the registry lock again, so read the file itself.
	if !s.goneAndActive(id) {
		return nil
	}
	if err := ensureDir(filepath.Join(s.root, filepath.FromSlash(archiveDir))); err != nil {
		return err
	}
	return os.Rename(s.entryPath(activeDir, id), s.entryPath(archiveDir, id))
}
