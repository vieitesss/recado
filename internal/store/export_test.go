package store

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// OnParse reports the name of every mailbox file s parses.
func OnParse(s *Store, saw func(name string)) {
	s.parsed = func(path string) { saw(filepath.Base(path)) }
}

// OnEntryRead reports every registry entry file s reads.
func OnEntryRead(s *Store, saw func()) {
	s.entryRead = func(string) { saw() }
}

// OnOutboxIDRead reports every time s decodes the outbox's first record.
func OnOutboxIDRead(s *Store, saw func()) {
	s.outboxRead = saw
}

// OnOutboxIDBytes reports how many outbox bytes s reads to decide its id.
func OnOutboxIDBytes(s *Store, saw func(n int64)) {
	s.outboxBytes = saw
}

// SetOutboxClock sets the time cachedOutboxID compares mtimes against.
func SetOutboxClock(now func() time.Time) (restore func()) {
	old := outboxNow
	outboxNow = now
	return func() { outboxNow = old }
}

// FailReceiptWrites makes every later receipt write fail.
func FailReceiptWrites(s *Store) {
	s.write = func(f *os.File, data []byte) (int, error) {
		if filepath.Base(f.Name()) != "receipts.jsonl" {
			return f.Write(data)
		}
		return 0, errors.New("disk full")
	}
}
