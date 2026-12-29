package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
)

// AppendOutbox stores an upstream envelope as a complete line under flock.
func (s *Store) AppendOutbox(env envelope.Envelope) error {
	return s.AppendOutboxAll([]envelope.Envelope{env})
}

// AppendOutboxAll is AppendOutbox for several envelopes, in one write.
func (s *Store) AppendOutboxAll(envs []envelope.Envelope) error {
	var lines []byte
	for _, env := range envs {
		line, err := env.Line()
		if err != nil {
			return err
		}
		lines = append(lines, line...)
	}
	f, err := LockFile(filepath.Join(s.root, "outbox.jsonl"), os.O_RDWR|os.O_APPEND|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer Unlock(f)
	return s.AppendLines(f, lines, Synced)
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
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		env, err := decodeOutboxRecord(line)
		if err != nil {
			s.warnDamaged(f, start, err)
			continue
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

func decodeOutboxRecord(line []byte) (envelope.Envelope, error) {
	env, err := envelope.Decode(line)
	if err != nil {
		return envelope.Envelope{}, err
	}
	if !env.To.Upstream {
		return envelope.Envelope{}, fmt.Errorf("invalid outbox recipient %q", env.To)
	}
	return env, nil
}

func (s *Store) warnDamaged(f *os.File, offset int64, cause error) {
	if s.Warn == nil {
		return
	}
	line, err := lineNumberAt(f, offset)
	if err != nil {
		line = 0
	}
	fmt.Fprintf(s.Warn, "warning: outbox.jsonl line %d at byte %d: skipping damaged record: %v\n", line, offset, cause)
}

func lineNumberAt(f *os.File, offset int64) (int, error) {
	n := 1
	buf := make([]byte, 32<<10)
	for at := int64(0); at < offset; {
		want := int64(len(buf))
		if left := offset - at; left < want {
			want = left
		}
		got, err := f.ReadAt(buf[:want], at)
		if got > 0 {
			n += bytes.Count(buf[:got], []byte{'\n'})
			at += int64(got)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if got == 0 {
			break
		}
	}
	return n, nil
}

// outboxMtimeWindow is how recent an outbox mtime may be before stat evidence
// is trusted on its own. Coarse filesystem timestamps can give a same-size
// rewrite the same mtime, so within this window the cached bytes are checked.
const outboxMtimeWindow = 2 * time.Second

// outboxIDCache remembers the first readable record's id and the bytes through
// it, so idle polls do not reread the outbox. old records that the mtime was
// already outside outboxMtimeWindow when this evidence was cached.
type outboxIDCache struct {
	mu   sync.Mutex
	info os.FileInfo
	id   string
	hash [32]byte
	len  int64
	old  bool
}

func (s *Store) outboxNow() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// cachedOutboxID returns the outbox id for f, reusing the last decoded id
// while the outbox stat evidence is unchanged and its mtime was already old
// enough when that evidence was cached that a later write could not share it.
// Otherwise it compares the cached bytes through the first readable record,
// and once the window has passed that checked evidence counts as old.
func (s *Store) cachedOutboxID(f *os.File, info os.FileInfo) (string, error) {
	return s.outboxCache.lookup(f, info, s.outboxNow(), s.outboxRead, s.outboxBytes)
}

func (c *outboxIDCache) lookup(f *os.File, info os.FileInfo, now time.Time, read func(), bytesRead func(int64)) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info != nil &&
		os.SameFile(c.info, info) &&
		c.info.Size() == info.Size() &&
		c.info.ModTime().Equal(info.ModTime()) {
		if c.old {
			return c.id, nil
		}
		sum, n, err := hashPrefix(f, c.len)
		if err != nil {
			return "", err
		}
		if bytesRead != nil {
			bytesRead(n)
		}
		if n == c.len && sum == c.hash {
			if now.Sub(info.ModTime()) >= outboxMtimeWindow {
				c.old = true
			}
			return c.id, nil
		}
	}
	if read != nil {
		read()
	}
	id, n, sum, err := outboxScan(f)
	if err != nil {
		return "", err
	}
	if bytesRead != nil {
		bytesRead(n)
	}
	c.info = info
	c.id = id
	c.hash = sum
	c.len = n
	c.old = now.Sub(info.ModTime()) >= outboxMtimeWindow
	return id, nil
}

func hashPrefix(f *os.File, n int64) ([32]byte, int64, error) {
	h := sha256.New()
	var got int64
	if n > 0 {
		copied, err := io.Copy(h, io.NewSectionReader(f, 0, n))
		if err != nil {
			return [32]byte{}, 0, err
		}
		got = copied
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, got, nil
}

// outboxScan names the outbox in f: the envelope id of its first readable
// complete record, whichever name that record is for. It also fingerprints the
// bytes through that record, so unchanged polls need no decode. A file with no
// readable record has an empty id and is fingerprinted through its end.
func outboxScan(f *os.File) (id string, n int64, sum [32]byte, err error) {
	h := sha256.New()
	r := bufio.NewReader(io.NewSectionReader(f, 0, math.MaxInt64))
	for {
		line, rerr := r.ReadBytes('\n')
		if errors.Is(rerr, io.EOF) {
			if len(line) > 0 {
				h.Write(line)
				n += int64(len(line))
			}
			copy(sum[:], h.Sum(nil))
			return "", n, sum, nil
		}
		if rerr != nil {
			return "", 0, [32]byte{}, rerr
		}
		h.Write(line)
		n += int64(len(line))
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		env, derr := decodeOutboxRecord(line)
		if derr != nil {
			continue
		}
		copy(sum[:], h.Sum(nil))
		return env.ID, n, sum, nil
	}
}
