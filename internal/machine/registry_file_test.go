package machine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// noUmask lets a test see exactly the modes that are asked for.
func noUmask(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
}

func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %v, want %v", path, got, want)
	}
}

func TestRegistryFileAndDirectoryArePrivate(t *testing.T) {
	noUmask(t)
	r := newRegistry(t)
	if err := r.Add("rpi", "ssh", "pi@rpi.lan"); err != nil {
		t.Fatal(err)
	}
	wantMode(t, filepath.Dir(r.Path), 0o700)
	wantMode(t, r.Path, 0o600)

	if err := os.Chmod(r.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("rpi"); err != nil {
		t.Fatal(err)
	}
	wantMode(t, r.Path, 0o600)
}

// A dotfile manager keeps machines.toml elsewhere and links to it.
func TestChangesWriteThroughASymlink(t *testing.T) {
	for name, tc := range map[string]struct {
		relative, dangling, noDirectory bool
	}{
		"absolute link":                     {},
		"relative link":                     {relative: true},
		"dangling absolute link":            {dangling: true},
		"dangling relative link":            {relative: true, dangling: true},
		"dangling link to no directory yet": {relative: true, dangling: true, noDirectory: true},
	} {
		t.Run(name, func(t *testing.T) {
			noUmask(t)
			r := newRegistry(t)
			dir := filepath.Dir(filepath.Dir(r.Path))
			final := filepath.Join(dir, "dotfiles", "machines.toml")
			target := final
			if tc.relative {
				target = filepath.Join("..", "dotfiles", "machines.toml")
			}
			if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, r.Path); err != nil {
				t.Fatal(err)
			}
			if !tc.noDirectory {
				if err := os.Mkdir(filepath.Dir(final), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.dangling {
				if err := os.WriteFile(final, []byte("# mine\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			linked := func(want ...Machine) {
				t.Helper()
				if got, err := os.Readlink(r.Path); err != nil || got != target {
					t.Errorf("machines.toml links to %q, %v; want it left linking to %q", got, err, target)
				}
				got, err := (&Registry{Path: final, Kinds: r.Kinds}).List()
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("the linked file lists %v, %v; want %v", got, err, want)
				}
			}

			if err := r.Add("rpi", "ssh", "pi@rpi.lan"); err != nil {
				t.Fatal(err)
			}
			linked(Machine{"rpi", "ssh", "pi@rpi.lan"})
			wantMode(t, final, 0o600)
			wantMode(t, filepath.Dir(final), 0o700)

			if err := r.Remove("rpi"); err != nil {
				t.Fatal(err)
			}
			linked()

			// The lock stays beside the linked file.
			if _, err := os.Stat(final + ".lock"); err != nil {
				t.Errorf("no lock file beside the linked file: %v", err)
			}
			if _, err := os.Stat(r.Path + ".lock"); !os.IsNotExist(err) {
				t.Errorf("a lock file beside the link: %v", err)
			}
		})
	}
}

func TestTwoLinksToTheSameFileShareALock(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "dotfiles", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	var registries []*Registry
	for i := 0; i < 2; i++ {
		link := filepath.Join(dir, fmt.Sprintf("config%d", i), "recado", "machines.toml")
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(final, link); err != nil {
			t.Fatal(err)
		}
		registries = append(registries, &Registry{Path: link, Kinds: DefaultKinds()})
	}
	const count = 40
	start := make(chan struct{})
	errs := make(chan error, count*len(registries))
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		for j, r := range registries {
			name := fmt.Sprintf("m%d-%03d", j, i)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- r.Add(name, "ssh", name)
			}()
		}
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	got, err := registries[0].List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != count*len(registries) {
		t.Fatalf("got %d machines after %d successful adds", len(got), count*len(registries))
	}
	if _, err := os.Stat(final + ".lock"); err != nil {
		t.Errorf("no lock file beside the linked file: %v", err)
	}
	for _, r := range registries {
		if _, err := os.Stat(r.Path + ".lock"); !os.IsNotExist(err) {
			t.Errorf("a lock file beside %s: %v", r.Path, err)
		}
	}
}

// A dotfile manager can link machines.toml into a directory nobody writes to.
func TestAFailedWriteNamesTheRegistryFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	r := newRegistry(t)
	dotfiles := t.TempDir()
	final := filepath.Join(dotfiles, "machines.toml")
	if err := os.WriteFile(final, []byte("[machines.rpi]\nkind = \"ssh\"\ntarget = \"pi\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(final, r.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dotfiles, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dotfiles, 0o700) })

	for step, err := range map[string]error{"Add": r.Add("nas", "ssh", "nas"), "Remove": r.Remove("rpi")} {
		if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), r.Path) {
			t.Errorf("%s: %v, want a permission error naming %s", step, err, r.Path)
		}
	}
}
