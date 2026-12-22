package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// AppendLines appends whole lines to f, which the caller holds locked and opened
// for appending. It first trims a torn tail. With sync, the lines are on disk
// when it returns. When it returns an error, none of the lines are stored.
func (s *Store) AppendLines(f *os.File, lines []byte, sync bool) error {
	if err := TrimTail(f); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	before := info.Size()
	write := (*os.File).Write
	if s.write != nil {
		write = s.write
	}
	_, err = write(f, lines)
	if err == nil && sync {
		err = s.fsync(f)
		// A new file is lost with its lines until its directory entry is on
		// disk too.
		if err == nil && before == 0 {
			err = s.syncDirs(f.Name())
		}
	}
	if err != nil {
		if terr := f.Truncate(before); terr != nil {
			return fmt.Errorf("%w (and the partial line could not be removed: %v)", err, terr)
		}
		return err
	}
	return nil
}

// SyncStored puts on disk what is already stored in the file at path, whose
// writer may have died between its write and its sync.
func (s *Store) SyncStored(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := s.fsync(f); err != nil {
		return err
	}
	return s.syncDirs(path)
}

// syncDirs syncs the directory of the file at path and each one above it, up to
// the one that holds the state root: any of them may have just been created.
func (s *Store) syncDirs(path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		rel, err := filepath.Rel(s.root, dir)
		inRoot := err == nil && filepath.IsLocal(rel)
		// The root may be in a directory that cannot be synced, which must not
		// stop every send.
		if err := s.syncDir(dir); err != nil && (inRoot || !cannotSync(err)) {
			return err
		}
		if !inRoot || dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// cannotSync reports whether err says that a directory is not recado's to open,
// or that its filesystem does not support syncing one.
func cannotSync(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP)
}

func (s *Store) syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.fsync(f)
}

func (s *Store) fsync(f *os.File) error {
	if s.Fsync != nil {
		return s.Fsync(f)
	}
	return f.Sync()
}
