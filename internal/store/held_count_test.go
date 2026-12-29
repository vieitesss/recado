package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCountHeldCountsEntriesWithoutOpeningOrCreating(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	n, err := At(root).CountHeld("beta1111")
	if err != nil || n != 0 {
		t.Fatalf("count with no folder = %d, %v; want 0", n, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("counting created %s: %v", root, err)
	}

	st, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"one", "two"} {
		if err := st.EnqueueHeld("beta1111", heldTestEnv(t, body, 0), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	queue := filepath.Join(root, "held", "beta1111", "queue")
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(queue, name), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A damaged entry is still in the queue until a reader sets it aside, and
	// only opening it would tell.
	write(heldEntryName(9, "damaged"))
	write("notes.txt")
	write("." + heldEntryName(10, "pending"))
	if err := os.Mkdir(filepath.Join(queue, heldEntryName(11, "folder")), 0o700); err != nil {
		t.Fatal(err)
	}
	// Unreadable files show that counting opens none.
	for _, name := range heldTestQueueFiles(t, root, "beta1111") {
		if err := os.Chmod(filepath.Join(queue, name), 0); err != nil {
			t.Fatal(err)
		}
	}

	n, err = At(root).CountHeld("beta1111")
	if err != nil || n != 3 {
		t.Fatalf("count = %d, %v; want 3", n, err)
	}
	if after := heldTestQueueFiles(t, root, "beta1111"); len(after) != 4 {
		t.Errorf("counting changed the queue: %v", after)
	}
}

func TestCountHeldReportsAQueueItCannotRead(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "held", "beta1111")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "queue"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := At(root).CountHeld("beta1111"); err == nil {
		t.Errorf("count = %d, want an error", n)
	}
	if _, err := At(root).CountHeld("../beta1111"); err == nil {
		t.Error("an id that is no folder name was accepted")
	}
}
