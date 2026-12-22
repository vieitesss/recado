package relay

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

// What a Relay saves is as private as the rest of the state directory.
func TestSavedRelayStateIsPrivate(t *testing.T) {
	base := filepath.Join(t.TempDir(), "rpi")
	failures, err := openFailureStore(base+".undeliverable-state", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for path, save := range map[string]func() error{
		base + ".cursor":              func() error { return writeCursor(base, 7) },
		base + ".outbox-id":           func() error { return writeOutboxID(base, "box") },
		base + ".undeliverable-state": func() error { _, err := failures.since("id", time.Now()); return err },
	} {
		// Whatever mode a file there had, the one put in its place is private.
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		delete(failures.first, "id")
		if err := save(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != store.FileMode {
			t.Errorf("%s has mode %v, want %v", filepath.Base(path), got, store.FileMode)
		}
	}
}
