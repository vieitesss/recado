package skill

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestHooksModes(t *testing.T) {
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
	path := filepath.Join(t.TempDir(), "claude", "settings.json")
	hooks := claudeSettings(path)

	if err := hooks.Install(); err != nil {
		t.Fatal(err)
	}
	wantMode(t, path, 0o644)
	wantMode(t, filepath.Dir(path), 0o755)

	// A settings file that exists keeps the mode its owner gave it.
	all := hooks.Entries
	for i, mode := range []os.FileMode{0o600, 0o640, 0o664} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		hooks.Entries = all[:1+i%2] // a change, so that Install writes
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		wantMode(t, path, mode)
	}
}
