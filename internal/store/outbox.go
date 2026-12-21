package store

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/vieitesss/recado/internal/envelope"
)

// AppendOutbox stores an upstream envelope as a complete line under flock.
func (s *Store) AppendOutbox(env envelope.Envelope) error {
	line, err := env.Line()
	if err != nil {
		return err
	}
	f, err := LockFile(filepath.Join(s.root, "outbox.jsonl"), os.O_RDWR|os.O_APPEND|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	if err := TrimTail(f); err != nil {
		return err
	}
	_, err = f.Write(line)
	return err
}

// ErrInvalidOutboxOffset means an offset is not a complete record boundary.
var ErrInvalidOutboxOffset = errors.New("invalid outbox offset")

// OutboxRecord carries an envelope and the byte position immediately after it.
// Others counts, by Upstream machine name, the records skipped since the
// previous record because they are addressed to another machine.
type OutboxRecord struct {
	Offset   int64             `json:"offset"`
	Envelope envelope.Envelope `json:"envelope"`
	Others   map[string]int    `json:"others,omitempty"`
}

// OutboxBatch is what ReadOutbox found after an offset: the records for the
// requested Upstream names, the end position, which includes records
// addressed to other names, and the count of those other records after the
// last returned record.
type OutboxBatch struct {
	Records []OutboxRecord
	Others  map[string]int
	End     int64
}

// ReadOutbox reads complete records after a byte offset addressed to any of
// names, the names one Upstream machine goes by.
func (s *Store) ReadOutbox(after int64, names []string) (OutboxBatch, error) {
	records, others, end, err := s.readOutbox(after, names)
	return OutboxBatch{Records: records, Others: others, End: end}, err
}

func (s *Store) readOutbox(after int64, names []string) ([]OutboxRecord, map[string]int, int64, error) {
	if after < 0 {
		return nil, nil, after, fmt.Errorf("%w: %d is negative", ErrInvalidOutboxOffset, after)
	}
	path := filepath.Join(s.root, "outbox.jsonl")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		if after == 0 {
			return nil, nil, 0, nil
		}
		return nil, nil, after, fmt.Errorf("%w: %d beyond end", ErrInvalidOutboxOffset, after)
	}
	if err != nil {
		return nil, nil, after, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return nil, nil, after, err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	info, err := f.Stat()
	if err != nil {
		return nil, nil, after, err
	}
	if after > info.Size() {
		return nil, nil, after, fmt.Errorf("%w: %d beyond end", ErrInvalidOutboxOffset, after)
	}
	if after > 0 {
		var b [1]byte
		if _, err := f.ReadAt(b[:], after-1); err != nil {
			return nil, nil, after, err
		}
		if b[0] != '\n' {
			return nil, nil, after, fmt.Errorf("%w: %d is not a line boundary", ErrInvalidOutboxOffset, after)
		}
	}
	if _, err := f.Seek(after, io.SeekStart); err != nil {
		return nil, nil, after, err
	}
	r := bufio.NewReader(f)
	pos := after
	var records []OutboxRecord
	var others map[string]int
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return records, others, pos, nil
		}
		if err != nil {
			return nil, nil, pos, err
		}
		pos += int64(len(line))
		env, err := envelope.Decode(line)
		if err != nil {
			return nil, nil, pos, fmt.Errorf("outbox at %d: %w", pos-int64(len(line)), err)
		}
		if !env.To.Upstream {
			return nil, nil, pos, fmt.Errorf("invalid outbox recipient %q", env.To)
		}
		if !slices.Contains(names, env.To.Machine) {
			if others == nil {
				others = map[string]int{}
			}
			others[env.To.Machine]++
			continue
		}
		records = append(records, OutboxRecord{Offset: pos, Envelope: env, Others: others})
		others = nil
	}
}
