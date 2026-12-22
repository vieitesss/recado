package store

import (
	"errors"
	"os"
	"path/filepath"
)

// OnParse reports the name of every mailbox file s parses.
func OnParse(s *Store, saw func(name string)) {
	s.parsed = func(path string) { saw(filepath.Base(path)) }
}

// OnEntryRead reports every registry entry file s reads.
func OnEntryRead(s *Store, saw func()) {
	s.entryRead = func(string) { saw() }
}

// FailReceiptWrites makes every later receipt write fail.
func FailReceiptWrites(s *Store) {
	s.write = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
}
