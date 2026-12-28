package launch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func localTempRoot(f *fixture) string {
	return filepath.Join(f.home, ".cache", "recado", "tmp")
}

func writeLocalTempFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s/%s: %v", dir, name, err)
	}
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
		writeLocalTempFile(t, own, "scratch.txt", "mine")
		writeLocalTempFile(t, filepath.Join(own, "nested"), "file", "nested")
		writeLocalTempFile(t, other, "keep.txt", "other")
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
		writeLocalTempFile(t, filepath.Join(victim, "abc123"), "victim.txt", "keep")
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
		writeLocalTempFile(t, victim, "victim.txt", "keep")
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
		writeLocalTempFile(t, victim, "victim.txt", "keep")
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
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("own temp dir still exists: %v", err)
		}
	})

	t.Run("invalid suffix is not removed", func(t *testing.T) {
		f := newCloseNoGitFixture(t)
		tmpRoot := localTempRoot(f)
		target := filepath.Join(tmpRoot, "BAD123")
		writeLocalTempFile(t, target, "keep.txt", "keep")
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
		writeLocalTempFile(t, outsideOne, "keep.txt", "keep")
		writeLocalTempFile(t, outsideTwo, "keep.txt", "keep")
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
		writeLocalTempFile(t, tmpRoot, "abc123", "not a dir")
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
}
