package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestArchiveRemovesOnlyOldLeftoverTemps(t *testing.T) {
	s, root := open(t)
	dir := filepath.Join(root, "agents")
	if err := os.MkdirAll(dir, DirMode); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	write := func(name string, mod time.Time) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), FileMode); err != nil {
			t.Fatal(err)
		}
		if !mod.IsZero() {
			if err := os.Chtimes(path, mod, mod); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}

	stale := []string{
		write(".sub-1.json.123", old),
		write(".vanished.json.9", old),
		write("."+strings.Repeat("a", 100)+".7", old),
	}
	fresh := write(".fresh.json.1", time.Time{})
	keep := []string{
		write(".keep", old),
		write(".sub-1.json", old),
		write("notes.txt", old),
	}
	oldDir := filepath.Join(dir, ".dir.json.1")
	if err := os.Mkdir(oldDir, DirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldDir, old, old); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, oldDir)

	archiveGone(t, s, "")

	for _, path := range stale {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was not removed: %v", filepath.Base(path), err)
		}
	}
	for _, path := range append(keep, fresh) {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(path), err)
		}
	}
}

func TestArchiveKeepsStaleTempsThatAreDirectoriesOrSymlinks(t *testing.T) {
	s, root := open(t)
	dir := filepath.Join(root, "agents")
	if err := os.MkdirAll(dir, DirMode); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)

	oldDir := filepath.Join(dir, ".sub-1.json.123")
	if err := os.Mkdir(oldDir, DirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldDir, old, old); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("keep"), FileMode); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".sub-2.json.456")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	ts := unix.NsecToTimespec(old.UnixNano())
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, link, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatal(err)
	}

	archiveGone(t, s, "")

	for _, path := range []string{oldDir, link, target} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(path), err)
		}
	}
}

func TestArchiveRemovesStaleTempsWithinItsBounds(t *testing.T) {
	s, root := open(t)
	dir := filepath.Join(root, "agents")
	if err := os.MkdirAll(dir, DirMode); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	const total = archiveLimit + 5
	for i := range total {
		path := filepath.Join(dir, fmt.Sprintf(".sub-%04d.json.1", i))
		if err := os.WriteFile(path, []byte("x"), FileMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	remaining := func() int {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".sub-") {
				n++
			}
		}
		return n
	}

	archiveGone(t, s, "")
	left := remaining()
	if removed := total - left; removed == 0 || removed > archiveLimit {
		t.Fatalf("first call removed %d stale temps, want 1..%d", removed, archiveLimit)
	}
	if left == 0 {
		t.Fatal("first call removed every stale temp, want the rest left for a later call")
	}
	archiveGone(t, s, "")
	if left := remaining(); left != 0 {
		t.Errorf("second call left %d stale temps", left)
	}
}
