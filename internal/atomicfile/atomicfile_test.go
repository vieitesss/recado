package atomicfile_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/atomicfile"
)

// withFile returns a directory holding one file, "f", that reads "old".
func withFile(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s reads %q, %v; want %q", path, got, err, want)
	}
}

func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %v, want %v", path, got, want)
	}
}

func TestWriteGivesTheFileExactlyTheMode(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	dir, path := withFile(t)

	for _, mode := range []os.FileMode{0o644, 0o600, 0o755} {
		if err := atomicfile.Write(path, []byte("new"), mode); err != nil {
			t.Fatal(err)
		}
		wantContent(t, path, "new")
		wantMode(t, path, mode)
	}
	if got := names(t, dir); !slices.Equal(got, []string{"f"}) {
		t.Errorf("directory holds %q, want only the file", got)
	}
}

func TestPrepareLeavesTheOldFileUntilCommit(t *testing.T) {
	dir, path := withFile(t)

	pending, err := atomicfile.Prepare(path, []byte("new"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	wantContent(t, path, "old")
	got := names(t, dir)
	if len(got) != 2 || !strings.HasPrefix(got[0], ".f.") {
		t.Fatalf("directory holds %q, want the file and a hidden temporary one", got)
	}
	wantMode(t, filepath.Join(dir, got[0]), 0o600)

	if err := pending.Commit(); err != nil {
		t.Fatal(err)
	}
	pending.Discard()
	wantContent(t, path, "new")
	if got := names(t, dir); !slices.Equal(got, []string{"f"}) {
		t.Errorf("directory holds %q, want only the file", got)
	}
}

// A temporary name holds more than the name it stands in for, which may already
// be nearly as long as a file system allows.
func TestPrepareTakesANameNearTheLimit(t *testing.T) {
	// Each shift puts a cut at another place in the three-byte runes.
	for _, shift := range []string{"", "a", "aa"} {
		dir := t.TempDir()
		path := filepath.Join(dir, shift+strings.Repeat("€", 83))

		pending, err := atomicfile.Prepare(path, []byte("new"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		// Hidden, ending in the random digits, and UTF-8 as macOS demands.
		got := names(t, dir)
		if len(got) != 1 || !utf8.ValidString(got[0]) || !regexp.MustCompile(`^\..*\.[0-9]+$`).MatchString(got[0]) {
			t.Errorf("directory holds %q, want one temporary file", got)
		}
		if err := pending.Commit(); err != nil {
			t.Fatal(err)
		}
		wantContent(t, path, "new")
	}
}

func TestDiscardRemovesWhatWasNotCommitted(t *testing.T) {
	dir, path := withFile(t)

	pending, err := atomicfile.Prepare(path, []byte("new"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	pending.Discard()

	wantContent(t, path, "old")
	if got := names(t, dir); !slices.Equal(got, []string{"f"}) {
		t.Errorf("directory holds %q, want only the file", got)
	}
}

func TestAFailedWriteLeavesTheOldFileAndNoTemporaryOne(t *testing.T) {
	dir, path := withFile(t)
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	// No file may grow past 4 bytes, so writing the new content fails.
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 4, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	err := atomicfile.Write(path, []byte("too long to fit"), 0o600)
	if e := unix.Setrlimit(unix.RLIMIT_FSIZE, &limit); e != nil {
		t.Fatal(e)
	}

	if err == nil {
		t.Fatal("Write succeeded past the file size limit")
	}
	wantContent(t, path, "old")
	if got := names(t, dir); !slices.Equal(got, []string{"f"}) {
		t.Errorf("directory holds %q, want only the file", got)
	}
}

func TestAFailedRenameLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.MkdirAll(filepath.Join(path, "occupied"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := atomicfile.Write(path, []byte("new"), 0o600); err == nil {
		t.Fatal("Write replaced a directory")
	}
	if got := names(t, dir); !slices.Equal(got, []string{"f"}) {
		t.Errorf("directory holds %q, want only what was there", got)
	}
}
