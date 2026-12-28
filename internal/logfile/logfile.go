// Package logfile appends bounded entries to a lock-protected log file.
package logfile

import (
	"bytes"
	"io"
	"os"
	"syscall"

	"github.com/vieitesss/recado/internal/store"
)

// A log takes at most MaxSize on disk. An entry that does not fit first trims
// it to its newest KeptSize.
const (
	MaxSize      = 1 << 20
	KeptSize     = MaxSize / 2
	MaxEntrySize = 32 << 10
)

// Append writes entry at the end of the log at path, under its lock: a
// process that is exiting may share it with its successor. It reports whether
// it wrote it. It does not wait for the lock: the entry is dropped on purpose,
// so that a log held by another process stops no delivery.
func Append(path, entry string) bool {
	f, err := store.LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return false
	}
	defer store.Unlock(f)
	entry = Clip(entry)
	size, err := trim(f, MaxSize-int64(len(entry)))
	if err != nil {
		return false
	}
	_, err = f.WriteAt([]byte(entry), size)
	return err == nil
}

// Clip shortens an entry over MaxEntrySize to its two ends: the start says
// what failed and the end why.
func Clip(entry string) string {
	if len(entry) <= MaxEntrySize {
		return entry
	}
	const half = MaxEntrySize/2 - 32
	return entry[:half] + "\n[...]\n" + entry[len(entry)-half:]
}

// trim keeps f, when it is over limit, to its newest whole lines, and returns
// its size. It rewrites the file in place, so trimming takes no space on disk.
func trim(f *os.File, limit int64) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() <= limit {
		return info.Size(), nil
	}
	kept := make([]byte, KeptSize)
	if _, err := f.ReadAt(kept, info.Size()-KeptSize); err != nil && err != io.EOF {
		return 0, err
	}
	if i := bytes.IndexByte(kept, '\n'); i >= 0 && i < len(kept)-1 {
		kept = kept[i+1:]
	}
	if _, err := f.WriteAt(kept, 0); err != nil {
		return 0, err
	}
	return int64(len(kept)), f.Truncate(int64(len(kept)))
}
