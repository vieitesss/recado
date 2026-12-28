package listener

import (
	"fmt"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/logfile"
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
	return logfile.Append(l.path, entry)
}
