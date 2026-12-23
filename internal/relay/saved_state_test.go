package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/deliver"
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

// A state file is named after its Machine, so a long name leaves little room for
// the temporary file that replaces it.
func TestRelaySavesTheStateOfALongMachineName(t *testing.T) {
	base := filepath.Join(t.TempDir(), strings.Repeat("m", 235))
	now := time.Now()
	failures, err := openFailureStore(base+".undeliverable-state", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failures.since("id", now); err != nil {
		t.Errorf("save the first failure: %v", err)
	} else if saved, _, err := readFailures(base + ".undeliverable-state"); err != nil || !saved["id"].Equal(now) {
		t.Errorf("saved first failures = %v, %v; want id at %v", saved, err, now)
	}
	if err := writeOutboxID(base, "box"); err != nil {
		t.Errorf("save the outbox id: %v", err)
	} else if id, err := readOutboxID(base); err != nil || id != "box" {
		t.Errorf("saved outbox id = %q, %v; want box", id, err)
	}
}

// A Relay that dies while it saves leaves a temporary file behind. Replace takes
// the Machines from the names in that directory, and must not take it for one.
func TestReplaceIgnoresALeftoverTemporaryStateFile(t *testing.T) {
	st := streamStore(t)
	base, err := paths(st.Root(), "rpi")
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".cursor", ".outbox-id", ".undeliverable-state"} {
		if _, err := atomicfile.Prepare(base+suffix, []byte("1"), store.FileMode); err != nil {
			t.Fatal(err)
		}
	}

	r := Relay{Delivery: &deliver.Service{Store: st}}
	if got, err := r.Replace(); err != nil || len(got) != 0 {
		t.Errorf("Replace() = %+v, %v; want no Relay to replace", got, err)
	}
}
