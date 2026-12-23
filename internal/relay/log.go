package relay

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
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

// stderrDelay is how long what a connection printed may wait to be logged: one
// that reaches a watermark meanwhile logs nothing.
const stderrDelay = 1500 * time.Millisecond

// relayLog is a Machine's <base>.log. A failure equal to the last one logged is
// left out until the Relay works again, and so is stderr the log already has. A
// log that cannot be trimmed or written is left as it is: it must not stop
// deliveries.
type relayLog struct {
	path string
	now  func() time.Time

	// mu guards what follows: a connection logs its stderr from a timer.
	mu                    sync.Mutex
	lastFailure, lastNote string
	lastStderr            string // what the log last showed of a connection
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
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entry(stderr, err)
	l.failure(entry, entry)
}

// failure logs entry unless same is what the last failure logged had, and
// reports whether it wrote it. l.mu is held.
func (l *relayLog) failure(same, entry string) bool {
	l.failing = true
	if same = repeatKey(same); same == l.lastFailure {
		l.leftOut++
		return false
	}
	if !l.append(entry) {
		return false
	}
	l.lastFailure = same
	return true
}

// noted logs what is worth knowing and is no failure of the Relay.
func (l *relayLog) noted(entry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.note(entry, entry)
}

// note is failure for what noted logs.
func (l *relayLog) note(same, entry string) bool {
	if same = repeatKey(same); same == l.lastNote || !l.append(entry) {
		return false
	}
	l.lastNote = same
	return true
}

// Write logs one note.
func (l *relayLog) Write(p []byte) (int, error) {
	l.noted(string(p))
	return len(p), nil
}

// worked records that the Relay reached a watermark. After a failure it says
// so, and the next failure is logged whatever it is.
func (l *relayLog) worked() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastNote, l.lastStderr = "", ""
	if !l.failing {
		return
	}
	l.append(fmt.Sprintf("%s: working again; repeats left out: %d\n", l.timestamp(), l.leftOut))
	l.failing, l.leftOut, l.lastFailure = false, 0, ""
}

func (l *relayLog) entry(stderr string, err error) string {
	return fmt.Sprintf("%s%s: %v\n", endLine(stderr), l.timestamp(), err)
}

// endLine ends the last line of s, if there is one.
func endLine(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

func (l *relayLog) timestamp() string { return l.now().UTC().Format(time.RFC3339) }

// The parts of an entry that differ between tries of one failure: times, the
// age of an undeliverable message and the random names of temporary files, as
// atomicfile gives them: a dot, the name, a dot and a number.
var varying = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:?\d\d)?|\(age [^)]*\)|/\.[^/ :]+\.\d+`)

// repeatKey is what two entries share when one repeats the other.
func repeatKey(entry string) string {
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
// exiting may share it with its successor. It reports whether it wrote it. It
// does not wait for the lock: the entry is dropped on purpose, so that a log
// held by another process stops no delivery.
func (l *relayLog) append(entry string) bool {
	f, err := store.LockFile(l.path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return false
	}
	defer store.Unlock(f)
	entry = clip(entry)
	size, err := trimLog(f, maxLogSize-int64(len(entry)))
	if err != nil {
		return false
	}
	_, err = f.WriteAt([]byte(entry), size)
	return err == nil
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

// tail keeps the newest maxStderrSize written to it. When it drops anything it
// goes on from a line start, or mid-line when one line is over the limit.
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

// connStderr is what one connection printed on stderr. Until the connection
// reaches a watermark it is logged as it arrives, since ssh may print why it
// waits and then block. After that only a failure logs it.
type connStderr struct {
	log *relayLog

	// mu guards what follows: os/exec writes from a goroutine of its own. It is
	// taken before log.mu.
	mu       sync.Mutex
	tail     tail
	unlogged int // the newest bytes of tail that the log does not have
	due      *time.Timer
	settled  bool
}

func (c *connStderr) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tail.Write(p)
	c.unlogged = min(c.unlogged+len(p), len(c.tail.b))
	c.schedule()
	return len(p), nil
}

func (c *connStderr) schedule() {
	if !c.settled && c.due == nil {
		c.due = time.AfterFunc(stderrDelay, c.flush)
	}
}

// settle ends the logging of stderr as it arrives: the connection has reached a
// watermark or has ended.
func (c *connStderr) settle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settled = true
	if c.due != nil {
		c.due.Stop()
	}
}

// flush logs what the connection printed so far, and tries again later if the
// log cannot be written.
func (c *connStderr) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.due = nil
	if c.settled {
		return
	}
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	switch rest := c.rest(); {
	case rest == "":
		// A whole line like the last one logged is a repeat. One still open may
		// yet go on differently.
		open := len(c.tail.b) - bytes.LastIndexByte(c.tail.b, '\n') - 1
		c.unlogged = min(c.unlogged, open)
	case c.log.append(endLine(rest)):
		c.wrote()
	default:
		c.schedule()
	}
}

// failed logs the connection's failure: err, and what of its stderr the log
// does not have.
func (c *connStderr) failed(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	if c.log.failure(c.log.entry(c.tail.String(), err), c.log.entry(c.rest(), err)) {
		c.wrote()
	}
}

// noted is failed for an err that is no failure of the Relay.
func (c *connStderr) noted(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	if c.log.note(c.log.entry(c.tail.String(), err), c.log.entry(c.rest(), err)) {
		c.wrote()
	}
}

// rest is what the log does not have of the stderr: nothing when all of it so
// far is how the last connection logged started. Both locks are held.
func (c *connStderr) rest() string {
	if strings.HasPrefix(c.log.lastStderr, repeatKey(c.tail.String())) {
		return ""
	}
	return string(c.tail.b[len(c.tail.b)-c.unlogged:])
}

// wrote records that the log now has all of the stderr. Both locks are held.
func (c *connStderr) wrote() {
	c.unlogged = 0
	if all := c.tail.String(); all != "" {
		c.log.lastStderr = repeatKey(all)
	}
}
