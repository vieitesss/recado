package store

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/atomicfile"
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

// staleTempAge is how long a temporary file left by a registry rewrite may sit
// in the active directory before archiving removes it.
const staleTempAge = time.Hour

func (s *Store) entryPath(dir, id string) string {
	return filepath.Join(s.root, filepath.FromSlash(dir), id+".json")
}

// registryWait bounds how long a listing waits to hold the writers off.
const registryWait = time.Second

// lockRegistry takes how's flock on the active directory itself. Archiving
// holds it exclusively while it moves an entry, and so does a listing whose
// reads never settled while it reads once more; writing an entry, and a reader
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

// lockRegistryWithin is lockRegistry, giving up after wait if the lock is
// still held elsewhere, as by a stopped process.
func (s *Store) lockRegistryWithin(how int, wait time.Duration) (release func(), err error) {
	deadline := time.Now().Add(wait)
	for {
		release, err = s.lockRegistry(how | syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(5 * time.Millisecond)
	}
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
	if moves < archiveLimit && attempts < archiveAttempts {
		budget := min(archiveLimit-moves, archiveAttempts-attempts)
		if _, err := s.removeStaleTemps(time.Now(), budget); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// removeStaleTemps removes at most limit temporary files left by a registry
// rewrite in the active directory, older than staleTempAge. It removes nothing
// else.
func (s *Store) removeStaleTemps(now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	dir := filepath.Join(s.root, filepath.FromSlash(activeDir))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-staleTempAge)
	removed := 0
	var failed error
	for _, e := range entries {
		if removed == limit {
			break
		}
		if !leftoverTemp(e.Name()) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if failed == nil {
				failed = err
			}
			continue
		}
		if !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			if failed == nil {
				failed = err
			}
			continue
		}
		removed++
	}
	return removed, failed
}

// leftoverTemp reports whether name is a temporary file atomicfile.Prepare
// makes for a registry entry.
func leftoverTemp(name string) bool {
	if !strings.HasPrefix(name, ".") {
		return false
	}
	rest := name[1:]
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 || i == len(rest)-1 {
		return false
	}
	stem := rest[:i]
	if id, ok := strings.CutSuffix(stem, ".json"); ok && addr.ValidID(id) {
		return true
	}
	return len(stem) == atomicfile.MaxTempBase && addr.ValidID(stem)
}

func (s *Store) goneAndActive(id string) bool {
	a, err := s.readEntry(activeDir, id)
	return err == nil && a.KnownGone()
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
