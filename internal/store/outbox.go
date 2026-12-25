package store

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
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
	return s.AppendLines(f, line, Synced)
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
// last returned record. ID is the outbox's id, read under the same lock as the
// records.
type OutboxBatch struct {
	Records []OutboxRecord
	Others  map[string]int
	End     int64
	ID      string
}

// ReadOutbox reads complete records after a byte offset addressed to any of
// names, the names one Upstream machine goes by. On error the batch holds at
// most the outbox's id, which comes with ErrInvalidOutboxOffset.
func (s *Store) ReadOutbox(after int64, names []string) (OutboxBatch, error) {
	if after < 0 {
		return OutboxBatch{}, fmt.Errorf("%w: %d is negative", ErrInvalidOutboxOffset, after)
	}
	path := filepath.Join(s.root, "outbox.jsonl")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		if after == 0 {
			return OutboxBatch{}, nil
		}
		return OutboxBatch{}, fmt.Errorf("%w: %d beyond end", ErrInvalidOutboxOffset, after)
	}
	if err != nil {
		return OutboxBatch{}, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return OutboxBatch{}, err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	info, err := f.Stat()
	if err != nil {
		return OutboxBatch{}, err
	}
	id, err := s.cachedOutboxID(f, info)
	if err != nil {
		return OutboxBatch{}, err
	}
	failed := OutboxBatch{ID: id}
	if after > info.Size() {
		return failed, fmt.Errorf("%w: %d beyond end", ErrInvalidOutboxOffset, after)
	}
	if after > 0 {
		var b [1]byte
		if _, err := f.ReadAt(b[:], after-1); err != nil {
			return failed, err
		}
		if b[0] != '\n' {
			return failed, fmt.Errorf("%w: %d is not a line boundary", ErrInvalidOutboxOffset, after)
		}
	}
	if _, err := f.Seek(after, io.SeekStart); err != nil {
		return failed, err
	}
	r := bufio.NewReader(f)
	batch := OutboxBatch{End: after, ID: id}
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return batch, nil
		}
		if err != nil {
			return failed, err
		}
		start := batch.End
		batch.End += int64(len(line))
		env, err := decodeOutboxAttachmentEnvelope(line)
		if err != nil {
			return failed, fmt.Errorf("outbox at %d: %w", start, err)
		}
		if !env.To.Upstream {
			return failed, fmt.Errorf("invalid outbox recipient %q", env.To)
		}
		if !slices.Contains(names, env.To.Machine) {
			if batch.Others == nil {
				batch.Others = map[string]int{}
			}
			batch.Others[env.To.Machine]++
			continue
		}
		batch.Records = append(batch.Records, OutboxRecord{Offset: batch.End, Envelope: env, Others: batch.Others})
		batch.Others = nil
	}
}

// cachedOutboxID returns the outbox id for f, reusing the last decoded id
// while the outbox file is unchanged. An idle poll only stats the file.
func (s *Store) cachedOutboxID(f *os.File, info os.FileInfo) (string, error) {
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	if s.outboxCachedInfo != nil && os.SameFile(s.outboxCachedInfo, info) &&
		s.outboxCachedInfo.Size() == info.Size() &&
		s.outboxCachedInfo.ModTime().Equal(info.ModTime()) {
		return s.outboxCachedID, nil
	}
	if s.outboxRead != nil {
		s.outboxRead()
	}
	id, err := outboxID(f)
	if err != nil {
		return "", err
	}
	s.outboxCachedInfo = info
	s.outboxCachedID = id
	return id, nil
}

// outboxID names the outbox in f: the envelope id of its first complete record,
// whichever name that record is for. It is empty when there is none; reading a
// damaged record from the start fails anyway.
func outboxID(f *os.File) (string, error) {
	line, err := bufio.NewReader(io.NewSectionReader(f, 0, math.MaxInt64)).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	env, err := envelope.Decode(line)
	if err != nil {
		return "", nil
	}
	return env.ID, nil
}
