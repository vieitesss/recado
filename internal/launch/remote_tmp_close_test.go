package launch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/launch/state"
)

func remoteTempRoot(rf *remoteFixture) string {
	return filepath.Join(rf.remoteHome, filepath.FromSlash(state.TempDirRel))
}

func TestCloseRemovesRemoteSubagentTempDir(t *testing.T) {
	t.Parallel()

	t.Run("removes only its own directory", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		tmpRoot := remoteTempRoot(rf)
		own := filepath.Join(tmpRoot, suffix)
		other := filepath.Join(tmpRoot, "zzz999")
		writeAttachment(t, filepath.Join(own, "nested"), "file", "mine")
		writeAttachment(t, other, "keep.txt", "other")

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("remote temp dir still exists: %v", err)
		}
		if _, err := os.Stat(filepath.Join(other, "keep.txt")); err != nil {
			t.Fatalf("other remote suffix removed: %v", err)
		}
	})

	t.Run("missing directory is fine", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		if err := os.RemoveAll(filepath.Join(rf.remoteHome, ".cache")); err != nil {
			t.Fatalf("remove remote cache before close: %v", err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "warning") {
			t.Fatalf("missing remote temp dir warned:\n%s", stderr)
		}
	})

	t.Run("never follows a symlinked tmp folder", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		cacheDir := filepath.Join(rf.remoteHome, ".cache", "recado")
		victim := filepath.Join(rf.root, "remote-victim")
		writeAttachment(t, filepath.Join(victim, suffix), "victim.txt", "keep")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(cacheDir, "tmp")); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, suffix, "victim.txt")); err != nil {
			t.Fatalf("remote victim through symlinked tmp removed: %v", err)
		}
		assertContains(t, stderr, "warning")
	})

	t.Run("never follows a symlinked suffix", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		tmpRoot := remoteTempRoot(rf)
		victim := filepath.Join(rf.root, "remote-victim")
		writeAttachment(t, victim, "victim.txt", "keep")
		if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(tmpRoot, suffix)
		if err := os.Symlink(victim, link); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, "victim.txt")); err != nil {
			t.Fatalf("remote victim through symlinked suffix removed: %v", err)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("remote symlinked suffix was removed or changed: info=%v err=%v", info, err)
		}
		assertContains(t, stderr, "warning")
	})

	t.Run("does not follow symlinks inside the suffix folder", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		own := filepath.Join(remoteTempRoot(rf), suffix)
		victim := filepath.Join(rf.root, "remote-victim")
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

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(victim, "victim.txt")); err != nil {
			t.Fatalf("remote victim through inner symlink removed: %v", err)
		}
		if info, err := os.Stat(victim); err != nil || info.Mode().Perm() != 0o555 {
			t.Fatalf("remote victim permissions through inner symlink changed: info=%v err=%v", info, err)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("remote own temp dir still exists: %v", err)
		}
	})

	t.Run("follows symlinked cache path", func(t *testing.T) {
		for _, level := range []string{"cache", "recado"} {
			t.Run(level, func(t *testing.T) {
				rf := newRemoteFixture(t)
				launchRemoteForReturn(t, rf, "widget")
				rec := rf.onlyRecord()
				suffix := remoteSuffix(t, rec.Name)
				realCache := filepath.Join(rf.root, "remote-real-cache")
				var own string
				if err := os.RemoveAll(filepath.Join(rf.remoteHome, ".cache")); err != nil {
					t.Fatal(err)
				}
				if level == "cache" {
					own = filepath.Join(realCache, "recado", "tmp", suffix)
					writeAttachment(t, own, "scratch.txt", "mine")
					if err := os.Symlink(realCache, filepath.Join(rf.remoteHome, ".cache")); err != nil {
						t.Fatal(err)
					}
				} else {
					own = filepath.Join(realCache, "tmp", suffix)
					writeAttachment(t, own, "scratch.txt", "mine")
					if err := os.MkdirAll(filepath.Join(rf.remoteHome, ".cache"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(realCache, filepath.Join(rf.remoteHome, ".cache", "recado")); err != nil {
						t.Fatal(err)
					}
				}

				_, stderr, code := rf.run("close", rec.Name)
				if code != 0 {
					t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
				}
				if _, err := os.Stat(own); !os.IsNotExist(err) {
					t.Fatalf("remote temp dir behind symlinked %s still exists: %v\nstderr:\n%s", level, err, stderr)
				}
				if strings.Contains(stderr, "warning") {
					t.Fatalf("deleting remote temp dir behind symlinked %s warned:\n%s", level, stderr)
				}
			})
		}
	})

	t.Run("removes read-only directories inside the suffix", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		own := filepath.Join(remoteTempRoot(rf), suffix)
		mod := filepath.Join(own, "gopath", "pkg", "mod", "example.com", "m@v1.0.0")
		writeAttachment(t, mod, "go.mod", "module example.com/m\n")
		makeTreeReadOnly(t, own)
		t.Cleanup(func() { makeTreeWritable(own) })

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("remote read-only temp dir still exists: %v\nstderr:\n%s", err, stderr)
		}
		if strings.Contains(stderr, "warning") {
			t.Fatalf("deleting remote read-only temp dir warned:\n%s", stderr)
		}
	})

	t.Run("removes its directory when remote worktree is already gone", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := remoteSuffix(t, rec.Name)
		own := filepath.Join(remoteTempRoot(rf), suffix)
		writeAttachment(t, own, "scratch.txt", "mine")
		if err := os.RemoveAll(rec.CWD); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := rf.run("close", rec.Name)
		if code != 0 {
			t.Fatalf("close exit=%d stderr:\n%s", code, stderr)
		}
		if _, err := os.Stat(own); !os.IsNotExist(err) {
			t.Fatalf("remote temp dir survived gone-worktree close: %v", err)
		}
	})
}

func remoteSuffix(t *testing.T, name string) string {
	t.Helper()
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		t.Fatalf("subagent name %q has no valid suffix", name)
	}
	return suffix
}
