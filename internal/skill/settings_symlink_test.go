package skill

import (
	"os"
	"path/filepath"
	"testing"
)

// link makes path a symlink to target, as a dotfile manager does.
func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func wantLink(t *testing.T, path, target string) {
	t.Helper()
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("%s links to %q, %v; want it left linking to %q", path, got, err, target)
	}
}

func TestHooksWriteThroughASymlink(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arrange lays out dir and returns the settings path, the file it
		// finally points to, and every link on the way with its target.
		arrange func(t *testing.T, dir string) (path, final string, links map[string]string)
	}{
		{"relative link", func(t *testing.T, dir string) (string, string, map[string]string) {
			path, final := filepath.Join(dir, "home", "settings.json"), filepath.Join(dir, "dotfiles", "claude.json")
			link(t, "../dotfiles/claude.json", path)
			return path, final, map[string]string{path: "../dotfiles/claude.json"}
		}},
		{"chain of two", func(t *testing.T, dir string) (string, string, map[string]string) {
			path, middle := filepath.Join(dir, "home", "settings.json"), filepath.Join(dir, "stow", "settings.json")
			final := filepath.Join(dir, "dotfiles", "claude.json")
			link(t, middle, path)
			link(t, "../dotfiles/claude.json", middle)
			return path, final, map[string]string{path: middle, middle: "../dotfiles/claude.json"}
		}},
		{"relative link in a linked directory", func(t *testing.T, dir string) (string, string, map[string]string) {
			// ".." leaves the directory the link really is in, not "home".
			real := filepath.Join(dir, "deep", "claude")
			link(t, real, filepath.Join(dir, "home"))
			path, final := filepath.Join(dir, "home", "settings.json"), filepath.Join(dir, "deep", "claude.json")
			link(t, "../claude.json", filepath.Join(real, "settings.json"))
			return path, final, map[string]string{path: "../claude.json"}
		}},
	} {
		for _, dangling := range []bool{false, true} {
			name := tc.name
			if dangling {
				name += ", dangling"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.MkdirAll(filepath.Join(dir, "deep", "claude"), 0o755); err != nil {
					t.Fatal(err)
				}
				path, final, links := tc.arrange(t, dir)
				if !dangling {
					if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(final, []byte(usersSettings), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				h := claudeSettings(path)

				if err := h.Install(); err != nil {
					t.Fatal(err)
				}
				for path, target := range links {
					wantLink(t, path, target)
				}
				if got := commands(t, readSettings(t, final))["Stop"]; !contains(got, "recado hook claude turn-end --hold") {
					t.Errorf("the linked file's Stop hooks = %v, want recado's", got)
				}
				info, err := os.Lstat(final)
				if err != nil {
					t.Fatal(err)
				}
				if !dangling && info.Mode().Perm() != 0o600 {
					t.Errorf("the linked file's mode = %v, want 0600 kept", info.Mode())
				}

				if removed, err := h.Remove(); err != nil || !removed {
					t.Fatalf("Remove = %v, %v", removed, err)
				}
				for path, target := range links {
					wantLink(t, path, target)
				}
				if got := readFile(t, final); dangling && got != "{}\n" {
					t.Errorf("the linked file after remove = %q, want an empty object", got)
				}
			})
		}
	}
}

func TestFlatHooksRemoveEmptiesALinkedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	link(t, "real.json", path)
	h := agyHooks(path)
	if err := h.Install(); err != nil {
		t.Fatal(err)
	}

	if removed, err := h.Remove(); err != nil || !removed {
		t.Fatalf("Remove = %v, %v", removed, err)
	}

	wantLink(t, path, "real.json")
	if got := readFile(t, filepath.Join(dir, "real.json")); got != "{}\n" {
		t.Errorf("the linked file after remove = %q, want an empty object", got)
	}
}

// CODEX_HOME=. gives a settings path with no directory in it.
func TestHooksWriteABareFileName(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := claudeSettings("settings.json").Install(); err != nil {
		t.Fatal(err)
	}
	if got := commands(t, readSettings(t, "settings.json"))["Stop"]; !contains(got, "recado hook claude turn-end --hold") {
		t.Errorf("Stop hooks = %v, want recado's", got)
	}
}
