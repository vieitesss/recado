package listener

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/logfile"
)

func fixedClock() time.Time {
	return time.Unix(1700000000, 0).UTC()
}

func TestLogStaysWithinItsBounds(t *testing.T) {
	t.Run("oversized log is trimmed when opened", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "listener.log")
		var old strings.Builder
		for i := 0; old.Len() < 3*logfile.MaxSize; i++ {
			fmt.Fprintf(&old, "old line %08d\n", i)
		}
		if err := os.WriteFile(path, []byte(old.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		openLog(path, fixedClock)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > logfile.MaxSize {
			t.Errorf("log is %d bytes, want at most %d", info.Size(), logfile.MaxSize)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("log mode = %v, want 0600", info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(old.String(), "\n")
		last := lines[len(lines)-2] + "\n"
		if !strings.HasSuffix(string(data), last) {
			t.Errorf("log does not keep the newest whole lines; ends %.80q", data)
		}
	})

	t.Run("long entry is clipped and the log stays bounded", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "listener.log")
		log := openLog(path, fixedClock)
		var old strings.Builder
		for i := 0; old.Len() < logfile.MaxSize-40; i++ {
			fmt.Fprintf(&old, "old line %08d\n", i)
		}
		if err := os.WriteFile(path, []byte(old.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		log.line("%sTAIL", strings.Repeat("x", 3*logfile.MaxEntrySize))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > logfile.MaxSize {
			t.Errorf("log is %d bytes, want at most %d", info.Size(), logfile.MaxSize)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\n[...]\n") {
			t.Errorf("long entry was not clipped:\n%.200s", data)
		}
		if !strings.HasSuffix(string(data), "TAIL\n") {
			t.Errorf("clipped entry lost its end; ends %.80q", data)
		}
	})
}

func TestLogLeavesOutRepeatedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener.log")
	log := openLog(path, fixedClock)
	bindErr := errors.New("address already in use")
	log.bindFailure("127.0.0.1:1", bindErr)
	log.bindFailure("127.0.0.1:1", bindErr)
	log.bindFailure("127.0.0.1:1", bindErr)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "cannot listen on 127.0.0.1:1: address already in use"); n != 1 {
		t.Fatalf("bind failure logged %d times, want once:\n%s", n, data)
	}
	log.listening("127.0.0.1:1")
	if !strings.Contains(readFile(t, path), "listening on 127.0.0.1:1") {
		t.Fatal("listening line missing")
	}
	log.bindFailure("127.0.0.1:1", bindErr)
	if n := strings.Count(readFile(t, path), "cannot listen on"); n != 2 {
		t.Fatalf("bind failure after listening logged %d times total, want 2:\n%s", n, readFile(t, path))
	}

	broken := readError{readMachines, errors.New("broken")}
	log.readFailure(broken)
	log.readFailure(broken)
	log.readFailure(broken)
	data = []byte(readFile(t, path))
	if n := strings.Count(string(data), "cannot read machines.toml: broken"); n != 1 {
		t.Fatalf("read failure logged %d times, want once:\n%s", n, data)
	}
	log.readable()
	log.readable()
	if n := strings.Count(readFile(t, path), "can read machines again"); n != 1 {
		t.Fatalf("recovery logged %d times, want once:\n%s", n, readFile(t, path))
	}
	log.readFailure(broken)
	log.readFailure(readError{readRegistry, errors.New("locked")})
	log.readFailure(readError{readRegistry, errors.New("locked")})
	log.readFailure(readError{readKey, errors.New("corrupt")})
	log.readFailure(readError{readKey, errors.New("corrupt")})
	data = []byte(readFile(t, path))
	if n := strings.Count(string(data), "cannot read machines.toml: broken"); n != 2 {
		t.Fatalf("read failure after recovery logged %d times total, want 2:\n%s", n, data)
	}
	for _, want := range []string{
		"cannot read machines.toml: broken",
		"cannot read the registry: locked",
		"cannot read the key: corrupt",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("log lacks %q:\n%s", want, data)
		}
	}
	if n := strings.Count(string(data), "cannot read the registry: locked"); n != 1 {
		t.Errorf("registry failure logged %d times, want once:\n%s", n, data)
	}
	if n := strings.Count(string(data), "cannot read the key: corrupt"); n != 1 {
		t.Errorf("key failure logged %d times, want once:\n%s", n, data)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
