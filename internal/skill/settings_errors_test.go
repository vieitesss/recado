package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wantNaming(t *testing.T, err error, step, path string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("%s: %v, want an error naming %s", step, err, path)
	}
}

// lock makes the directory of path read-only for the rest of the test.
func lock(t *testing.T, path string) {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestHooksErrorsNameTheSettingsFile(t *testing.T) {
	t.Run("an event that is not a list", func(t *testing.T) {
		hooks := claudeSettings(writeSettings(t, `{"hooks": {"Stop": "no"}}`))
		_, err := hooks.Inspect()
		wantNaming(t, err, "Inspect", hooks.Path)
		wantNaming(t, hooks.Install(), "Install", hooks.Path)
		_, err = hooks.Remove()
		wantNaming(t, err, "Remove", hooks.Path)
	})

	// A flat file keeps what is not a list until recado has to add to it.
	t.Run("a flat event that is not a list", func(t *testing.T) {
		hooks := agyHooks(writeSettings(t, `{"recado": {"Stop": {}}}`))
		wantNaming(t, hooks.Install(), "Install", hooks.Path)
	})

	t.Run("a file in a directory that cannot be written", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes anywhere")
		}
		hooks := claudeSettings(writeSettings(t, usersSettings))
		if err := hooks.Install(); err != nil {
			t.Fatal(err)
		}
		lock(t, hooks.Path)
		hooks.Entries = hooks.Entries[:1]
		wantNaming(t, hooks.Install(), "Install", hooks.Path)
		_, err := hooks.Remove()
		wantNaming(t, err, "Remove", hooks.Path)
	})
}
