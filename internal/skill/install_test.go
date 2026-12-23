package skill

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// shim is a File large enough to be caught half-written, with its marker at the
// end so that a part of it reads as someone else's file.
func shim(path string) File {
	content := strings.Repeat("// line of a harness shim\n", 40_000) + "// " + MarkerShim + " \"1\"\n"
	return File{Path: path, Content: []byte(content), Mode: 0o644, Marker: MarkerShim}
}

func TestFileInstallNeverShowsPartialContent(t *testing.T) {
	f := shim(filepath.Join(t.TempDir(), "recado.ts"))
	if err := f.Install(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			if state, err := f.Inspect(); err != nil || state != Current {
				t.Errorf("Inspect during Install = %v, %v; want current", state, err)
				return
			}
		}
	})
	defer reader.Wait()
	defer close(done)

	for range 100 {
		if err := f.Install(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFileInstallGivesTheFileItsMode(t *testing.T) {
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
	path := filepath.Join(t.TempDir(), "extensions", "recado.ts")
	f := shim(path)

	for _, mode := range []os.FileMode{0o644, 0o755} {
		f.Mode = mode
		if err := f.Install(); err != nil {
			t.Fatal(err)
		}
		wantMode(t, path, mode)
	}
	wantMode(t, filepath.Dir(path), 0o755)
}

func TestFileInstallWritesThroughASymlink(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stale       bool // the link already points to an outdated copy
		noDirectory bool
	}{
		{name: "to an outdated copy", stale: true},
		{name: "dangling"},
		{name: "dangling into no directory yet", noDirectory: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path, final := filepath.Join(dir, "home", "recado.ts"), filepath.Join(dir, "dotfiles", "recado.ts")
			link(t, "../dotfiles/recado.ts", path)
			if !tc.noDirectory {
				if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.stale {
				if err := os.WriteFile(final, []byte("// "+MarkerShim+" \"0\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f := shim(path)

			if err := f.Install(); err != nil {
				t.Fatal(err)
			}

			wantLink(t, path, "../dotfiles/recado.ts")
			if got := readFile(t, final); got != string(f.Content) {
				t.Errorf("%s holds %d bytes, want the %d of the shim", final, len(got), len(f.Content))
			}
		})
	}
}

func TestFileInstallErrorNamesTheFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	f := shim(filepath.Join(t.TempDir(), "recado.ts"))
	old := "// " + MarkerShim + " \"0\"\n"
	if err := os.WriteFile(f.Path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	lock(t, f.Path)

	wantNaming(t, f.Install(), "Install", f.Path)

	if got := readFile(t, f.Path); got != old {
		t.Errorf("%s holds %q after a failed install, want %q", f.Path, got, old)
	}
}

func wantMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), mode)
	}
}
