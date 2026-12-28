package listener

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// The listener's log takes at most maxLogSize on disk, like a Relay's. An
// entry that does not fit first trims it to its newest keptLogSize.
const (
	maxLogSize   = 1 << 20
	keptLogSize  = maxLogSize / 2
	maxEntrySize = 32 << 10
)

type logFile struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	failKey string
	readKey string
}

// openLog creates the log at path, or brings one already there within the
// bound and to the mode of every state file.
func openLog(path string, now func() time.Time) *logFile {
	l := &logFile{path: path, now: now}
	l.append("")
	return l
}

func (l *logFile) timestamp() string {
	return l.now().UTC().Format(time.RFC3339)
}

func (l *logFile) line(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.append(l.timestamp() + ": " + fmt.Sprintf(format, args...) + "\n")
}

// bindFailure logs a bind error once until listening succeeds.
func (l *logFile) bindFailure(addr string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := addr + "\x00" + err.Error()
	if key == l.failKey {
		return
	}
	if l.append(l.timestamp() + ": cannot listen on " + addr + ": " + err.Error() + "\n") {
		l.failKey = key
	}
}

func (l *logFile) listening(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failKey = ""
	l.append(l.timestamp() + ": listening on " + addr + "\n")
}

// readFailure logs a failed read of machines.toml or the registry once until
// a later read succeeds.
func (l *logFile) readFailure(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := err.Error()
	if key == l.readKey {
		return
	}
	if l.append(l.timestamp() + ": cannot read machines: " + key + "\n") {
		l.readKey = key
	}
}

// readable logs that machines.toml and the registry can be read again, once
// per failure streak.
func (l *logFile) readable() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.readKey == "" {
		return
	}
	if l.append(l.timestamp() + ": can read machines again\n") {
		l.readKey = ""
	}
}

// Write logs a line from the Peer server. It never writes a message body or a
// key, since the Peer server only logs refusal metadata.
func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.append(string(p))
	return len(p), nil
}

func (l *logFile) append(entry string) bool {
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

// clip shortens an entry over maxEntrySize to its two ends.
func clip(entry string) string {
	if len(entry) <= maxEntrySize {
		return entry
	}
	const half = maxEntrySize/2 - 32
	return entry[:half] + "\n[...]\n" + entry[len(entry)-half:]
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
