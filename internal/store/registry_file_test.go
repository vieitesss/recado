package store

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
)

// An entry holds a session credential.
func TestRegistryEntryIsPrivate(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "agents", "sub-1.json")
	register(t, s, "sub-1", os.Getpid())
	requireMode(t, entry, 0o600)

	if err := os.Chmod(entry, 0o644); err != nil {
		t.Fatal(err)
	}
	register(t, s, "sub-1", os.Getpid())
	requireMode(t, entry, 0o600)
}

// A process that dies between writing an entry and putting it in place leaves
// its temporary file behind.
func TestListIgnoresALeftoverTemporaryFile(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	register(t, s, "sub-1", os.Getpid())
	leftover := filepath.Join(root, "agents", "sub-2.json")
	if _, err := atomicfile.Prepare(leftover, []byte(`{"harness":"claude"}`), FileMode); err != nil {
		t.Fatal(err)
	}

	agents, damaged, err := s.List(nil)
	if err != nil || len(damaged) != 0 || len(agents) != 1 || agents[0].ID != "sub-1" {
		t.Errorf("List() = %+v, %v, %v; want only sub-1", agents, damaged, err)
	}
}

// An entry is named <id>.json, so an id of 243 bytes leaves little room for the
// temporary file that replaces it.
func TestRegisterTakesALongID(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 243)
	register(t, s, id, os.Getpid())

	agents, _, err := s.List(nil)
	if err != nil || len(agents) != 1 || agents[0].ID != id {
		t.Errorf("List() = %+v, %v; want the one long id", agents, err)
	}
}

func TestAFailedRewriteLeavesNoTemporaryFile(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	// A directory where the entry goes makes the rename fail.
	dir := filepath.Join(root, "agents")
	if err := os.MkdirAll(filepath.Join(dir, "sub-1.json", "occupied"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := s.Rewrite(Agent{ID: "sub-1"}); err == nil {
		t.Fatal("Rewrite replaced a directory")
	}
	if got, err := os.ReadDir(dir); err != nil || len(got) != 1 {
		t.Errorf("agents holds %v, %v; want only what was there", got, err)
	}
}

// Writing and syncing an entry is the slow part of Rewrite, so it does not wait
// for the registry lock, let alone hold it.
func TestRewritePreparesTheEntryOutsideTheRegistryLock(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a := register(t, s, "sub-1", os.Getpid())
	release, err := s.lockRegistry(syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Rewrite(a) }()
	defer func() {
		release()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		found, err := filepath.Glob(filepath.Join(root, "agents", ".sub-1.json.*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no temporary file while the registry is locked")
		}
		time.Sleep(time.Millisecond)
	}
}
