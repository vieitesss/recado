package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGuardClipboardShadowsRealToolsAndPointsWaylandAway(t *testing.T) {
	real := t.TempDir()
	marker := filepath.Join(real, "ran")
	for _, name := range []string{"wl-copy", "pbcopy"} {
		script := []byte("#!/bin/sh\ntouch " + marker + "\n")
		if err := os.WriteFile(filepath.Join(real, name), script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", real)
	t.Setenv("WAYLAND_DISPLAY", "")

	cleanup, err := guardClipboard(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WAYLAND_DISPLAY"); got == "" {
		t.Error("guardClipboard left WAYLAND_DISPLAY empty, want a compositor that is not there")
	}
	for _, name := range []string{"wl-copy", "pbcopy"} {
		if err := exec.Command(name).Run(); err == nil {
			t.Errorf("guarded %s succeeded, want the stand-in to fail", name)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("guarded clipboard tool reached the real tool: %v", err)
	}
	cleanup()
	if got := os.Getenv("PATH"); got != real {
		t.Errorf("PATH after cleanup = %q, want %q", got, real)
	}
}
