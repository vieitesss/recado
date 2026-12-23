package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
