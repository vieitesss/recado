package launch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/launch/state"
)

func localTempRoot(f *fixture) string {
	return filepath.Join(f.home, filepath.FromSlash(state.TempDirRel))
}

func seedLocalTempRecord(f *fixture, name string) {
	f.t.Helper()
	f.seedRecord("", stateRecord{
		Window: "win-tmp",
		Block:  "b-tmp",
		Name:   name,
		Host:   "local",
	})
}

func TestCloseRemovesLocalSubagentTempDir(t *testing.T) {
	t.Parallel()

	t.Run("removes only its own directory", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		own := filepath.Join(tmpRoot, "abc123")
		other := filepath.Join(tmpRoot, "zzz999")
		writeAttachment(t, own, "scratch.txt", "mine")
		writeAttachment(t, filepath.Join(own, "nested"), "file", "nested")
		writeAttachment(t, other, "keep.txt", "other")
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("own temp dir still exists: %v", err)
		}
		if _, err := os.Stat(filepath.Join(other, "keep.txt")); err != nil {
			t.Fatalf("other suffix temp dir removed: %v", err)
		}
	})

	t.Run("missing directory is fine", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "warning") {
			t.Fatalf("missing temp dir warned:\n%s", stderr)
		}
	})

	t.Run("never follows a symlinked tmp folder", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		cacheDir := filepath.Join(f.home, ".cache", "recado")
		victim := filepath.Join(f.root, "victim")
		writeAttachment(t, filepath.Join(victim, "abc123"), "victim.txt", "keep")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(cacheDir, "tmp")); err != nil {
			t.Fatal(err)
		}
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, "abc123", "victim.txt")); err != nil {
			t.Fatalf("victim through symlinked tmp removed: %v", err)
		}
		assertContains(t, stderr, "warning")
	})

	t.Run("never follows a symlinked suffix folder", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		victim := filepath.Join(f.root, "victim")
		writeAttachment(t, victim, "victim.txt", "keep")
		if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(tmpRoot, "abc123")
		if err := os.Symlink(victim, link); err != nil {
			t.Fatal(err)
		}
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, "victim.txt")); err != nil {
			t.Fatalf("victim through symlinked suffix removed: %v", err)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlinked suffix was removed or changed: info=%v err=%v", info, err)
		}
		assertContains(t, stderr, "warning")
	})

	t.Run("does not follow symlinks inside the suffix folder", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		own := filepath.Join(tmpRoot, "abc123")
		victim := filepath.Join(f.root, "victim")
		writeAttachment(t, victim, "victim.txt", "keep")
		if err := os.Chmod(victim, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { makeTreeWritable(victim) })
		if err := os.MkdirAll(own, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(own, "link")); err != nil {
			t.Fatal(err)
		}
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, "victim.txt")); err != nil {
			t.Fatalf("victim through inner symlink removed: %v", err)
		}
		if info, err := os.Stat(victim); err != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("victim permissions through inner symlink changed: info=%v err=%v", info, err)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("own temp dir still exists: %v", err)
		}
	})

	t.Run("invalid suffix is not removed", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		target := filepath.Join(tmpRoot, "BAD123")
		writeAttachment(t, target, "keep.txt", "keep")
		seedLocalTempRecord(f, "subagent-build-BAD123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(target, "keep.txt")); err != nil {
			t.Fatalf("invalid suffix folder removed: %v", err)
		}
	})

	t.Run("hostile record name does not escape tmp folder", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		outsideOne := filepath.Join(f.home, ".cache", "victim")
		outsideTwo := filepath.Join(f.home, ".cache", "recado", "victim")
		writeAttachment(t, outsideOne, "keep.txt", "keep")
		writeAttachment(t, outsideTwo, "keep.txt", "keep")
		seedLocalTempRecord(f, "../../victim")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		for _, dir := range []string{outsideOne, outsideTwo} {
			if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
				t.Fatalf("hostile name deleted outside %s: %v", dir, err)
			}
		}
	})

	t.Run("non-directory child is refused with warning", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		writeAttachment(t, tmpRoot, "abc123", "not a dir")
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(tmpRoot, "abc123")); err != nil {
			t.Fatalf("non-directory child removed: %v", err)
		}
		assertContains(t, stderr, "warning")
	})

	t.Run("follows symlinked cache path", func(t *testing.T) {
		for _, level := range []string{"cache", "recado"} {
			t.Run(level, func(t *testing.T) {
				f := newCloseNoGitFixture(t)
				realCache := filepath.Join(f.root, "real-cache")
				var own string
				if level == "cache" {
					own = filepath.Join(realCache, "recado", "tmp", "abc123")
					writeAttachment(t, own, "scratch.txt", "mine")
					if err := os.Symlink(realCache, filepath.Join(f.home, ".cache")); err != nil {
						t.Fatal(err)
					}
				} else {
					own = filepath.Join(realCache, "tmp", "abc123")
					writeAttachment(t, own, "scratch.txt", "mine")
					if err := os.MkdirAll(filepath.Join(f.home, ".cache"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(realCache, filepath.Join(f.home, ".cache", "recado")); err != nil {
						t.Fatal(err)
					}
				}
				seedLocalTempRecord(f, "subagent-build-abc123")

				_, stderr, code := f.run("close", "win-tmp")
				if code != 0 {
					t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
				}
				if _, err := os.Stat(own); !os.IsNotExist(err) {
					t.Fatalf("temp dir behind symlinked %s still exists: %v\nstderr:\n%s", level, err, stderr)
				}
				if strings.Contains(stderr, "warning") {
					t.Fatalf("deleting temp dir behind symlinked %s warned:\n%s", level, stderr)
				}
			})
		}
	})

	t.Run("removes read-only directories inside the suffix folder", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		own := filepath.Join(localTempRoot(f), "abc123")
		mod := filepath.Join(own, "gopath", "pkg", "mod", "example.com", "m@v1.0.0")
		writeAttachment(t, mod, "go.mod", "module example.com/m\n")
		makeTreeReadOnly(t, own)
		t.Cleanup(func() { makeTreeWritable(own) })
		seedLocalTempRecord(f, "subagent-build-abc123")

		_, stderr, code := f.run("close", "win-tmp")
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("read-only temp dir still exists: %v\nstderr:\n%s", err, stderr)
		}
		if strings.Contains(stderr, "warning") {
			t.Fatalf("deleting read-only temp dir warned:\n%s", stderr)
		}
	})
}

func TestCloseDeletesLocalTempDirAfterStoppingProcesses(t *testing.T) {
	f := newCloseFixture(t)
	worktree := filepath.Join(f.tmpDir, "wt")
	createWorktree(t, f.repoDir, worktree, "wt")
	f.seedRecord("", stateRecord{
		Window: "win-1",
		Block:  "block-1",
		Name:   "subagent-build-abc123",
		CWD:    worktree,
		Host:   "local",
	})
	own := filepath.Join(localTempRoot(f), "abc123")
	writer := startProcInDir(t, worktree, "bash", "-c", `trap '' INT; dir="$1"; while :; do mkdir -p "$dir"; : > "$dir/live"; sleep 0.01; done`, "_", own)
	waitForCondition(t, "writer created temp file", func() bool {
		_, err := os.Stat(filepath.Join(own, "live"))
		return err == nil
	})
	f.useWindowPID("block-1", writer.pid)

	_, stderr, code := f.run("close", "win-1")
	if code != 0 {
		t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("temp dir survived close: %v\nstderr:\n%s", err, stderr)
	}
}

func makeTreeReadOnly(t *testing.T, root string) {
	t.Helper()
	var dirs, files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, path)
		} else {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, file := range files {
		if err := os.Chmod(file, 0o444); err != nil {
			t.Fatalf("chmod %s: %v", file, err)
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i], 0o555); err != nil {
			t.Fatalf("chmod %s: %v", dirs[i], err)
		}
	}
}

func makeTreeWritable(root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(path, 0o755)
		} else {
			_ = os.Chmod(path, 0o644)
		}
		return nil
	})
}
