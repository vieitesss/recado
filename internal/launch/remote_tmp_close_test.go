package launch_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func remoteTempRoot(rf *remoteFixture) string {
	return filepath.Join(rf.remoteHome, ".cache", "recado", "tmp")
}

func writeRemoteTempFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s/%s: %v", dir, name, err)
	}
}

func TestCloseRemovesRemoteSubagentTempDir(t *testing.T) {
	t.Parallel()

	t.Run("removes only its own directory", func(t *testing.T) {
		rf := newRemoteFixture(t)
		launchRemoteForReturn(t, rf, "widget")
		rec := rf.onlyRecord()
		suffix := rec.Name[len(rec.Name)-6:]
		tmpRoot := remoteTempRoot(rf)
		own := filepath.Join(tmpRoot, suffix)
		other := filepath.Join(tmpRoot, "zzz999")
		writeRemoteTempFile(t, filepath.Join(own, "nested"), "file", "mine")
		writeRemoteTempFile(t, other, "keep.txt", "other")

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
		if _, err := os.Stat(filepath.Join(rf.remoteHome, ".cache")); !os.IsNotExist(err) {
			t.Skipf("remote cache unexpectedly exists before close: %v", err)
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
		suffix := rec.Name[len(rec.Name)-6:]
		cacheDir := filepath.Join(rf.remoteHome, ".cache", "recado")
		victim := filepath.Join(rf.root, "remote-victim")
		writeRemoteTempFile(t, filepath.Join(victim, suffix), "victim.txt", "keep")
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
		suffix := rec.Name[len(rec.Name)-6:]
		tmpRoot := remoteTempRoot(rf)
		victim := filepath.Join(rf.root, "remote-victim")
		writeRemoteTempFile(t, victim, "victim.txt", "keep")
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

	t.Run("follows symlinked cache path", func(t *testing.T) {
		for _, level := range []string{"cache", "recado"} {
			t.Run(level, func(t *testing.T) {
				rf := newRemoteFixture(t)
				launchRemoteForReturn(t, rf, "widget")
				rec := rf.onlyRecord()
				suffix := rec.Name[len(rec.Name)-6:]
				realCache := filepath.Join(rf.root, "remote-real-cache")
				var own string
				if err := os.RemoveAll(filepath.Join(rf.remoteHome, ".cache")); err != nil {
					t.Fatal(err)
				}
				if level == "cache" {
					own = filepath.Join(realCache, "recado", "tmp", suffix)
					writeRemoteTempFile(t, own, "scratch.txt", "mine")
					if err := os.Symlink(realCache, filepath.Join(rf.remoteHome, ".cache")); err != nil {
						t.Fatal(err)
					}
				} else {
					own = filepath.Join(realCache, "tmp", suffix)
					writeRemoteTempFile(t, own, "scratch.txt", "mine")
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
		suffix := rec.Name[len(rec.Name)-6:]
		own := filepath.Join(remoteTempRoot(rf), suffix)
		mod := filepath.Join(own, "gopath", "pkg", "mod", "example.com", "m@v1.0.0")
		writeRemoteTempFile(t, mod, "go.mod", "module example.com/m\n")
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
}
