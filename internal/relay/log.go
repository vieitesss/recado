package relay

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// A Machine's log takes at most maxLogSize on disk. An entry that does not fit
// first trims it to its newest keptLogSize.
const (
	maxLogSize   = 1 << 20
	keptLogSize  = maxLogSize / 2
	maxEntrySize = 32 << 10
	// What is kept of the stderr of one connection, its newest bytes.
	maxStderrSize = 16 << 10
)

// relayLog is a Machine's <base>.log. A failure equal to the last one logged is
// left out until the Relay works again. A log that cannot be trimmed or written
// is left as it is: it must not stop deliveries.
type relayLog struct {
	path string
	now  func() time.Time

	lastFailure, lastNote string
	failing               bool
	leftOut               int // repeats of lastFailure
}

// openRelayLog creates the log at path, or brings one already there within the
// bound and to the mode of every state file.
func openRelayLog(path string, now func() time.Time) *relayLog {
	l := &relayLog{path: path, now: now}
	l.append("")
	return l
}

// failed logs a failure and what the transport said on stderr meanwhile, the
// two as one entry: the same error for another reason is logged again.
func (l *relayLog) failed(stderr string, err error) {
	l.failing = true
	entry := l.entry(stderr, err)
	if same := comparable(entry); same != l.lastFailure {
		l.lastFailure = same
		l.append(entry)
		return
	}
	l.leftOut++
}

// noted logs what is worth knowing and is no failure of the Relay.
func (l *relayLog) noted(entry string) {
	if same := comparable(entry); same != l.lastNote {
		l.lastNote = same
		l.append(entry)
	}
}

// Write logs one note.
func (l *relayLog) Write(p []byte) (int, error) {
	l.noted(string(p))
	return len(p), nil
}

// worked records that the Relay reached a watermark. After a failure it says
// so, and the next failure is logged whatever it is.
func (l *relayLog) worked() {
	l.lastNote = ""
	if !l.failing {
		return
	}
	l.append(fmt.Sprintf("%s: working again; repeats left out: %d\n", l.timestamp(), l.leftOut))
	l.failing, l.leftOut, l.lastFailure = false, 0, ""
}

func (l *relayLog) entry(stderr string, err error) string {
	if stderr != "" && !strings.HasSuffix(stderr, "\n") {
		stderr += "\n"
	}
	return fmt.Sprintf("%s%s: %v\n", stderr, l.timestamp(), err)
}

func (l *relayLog) timestamp() string { return l.now().UTC().Format(time.RFC3339) }

// The parts of an entry that differ between tries of one failure: times, the
// age of an undeliverable message and the random names of temporary files.
var varying = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:?\d\d)?|\(age [^)]*\)|/\.[^/ :]+\.\d+`)

func comparable(entry string) string {
	return clip(varying.ReplaceAllString(entry, "…"))
}

// clip shortens an entry over maxEntrySize to its two ends: the start says what
// failed and the end why.
func clip(entry string) string {
	if len(entry) <= maxEntrySize {
		return entry
	}
	const half = maxEntrySize/2 - 32
	return entry[:half] + "\n[...]\n" + entry[len(entry)-half:]
}

// append writes entry at the end of the log, under its lock: a Relay that is
// exiting may share it with its successor.
func (l *relayLog) append(entry string) {
	f, err := store.LockFile(l.path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return
	}
	defer store.Unlock(f)
	entry = clip(entry)
	size, err := trimLog(f, maxLogSize-int64(len(entry)))
	if err != nil {
		return
	}
	_, _ = f.WriteAt([]byte(entry), size)
}

// trimLog keeps f, when it is over limit, to its newest whole lines, and returns
// its size. It rewrites the file in place, so trimming takes no space on disk.
func trimLog(f *os.File, limit int64) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() <= limit {
		return info.Size(), nil
	}
	kept := make([]byte, keptLogSize)
	if _, err := f.ReadAt(kept, info.Size()-keptLogSize); err != nil && err != io.EOF {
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

// tail keeps the newest maxStderrSize written to it, from a line start when it
// had to drop anything.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - maxStderrSize; over > 0 {
		if i := bytes.IndexByte(t.b[over:], '\n'); i >= 0 && over+i < len(t.b)-1 {
			over += i + 1
		}
		t.b = t.b[:copy(t.b, t.b[over:])]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }
