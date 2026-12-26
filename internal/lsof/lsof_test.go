package lsof

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInsideDirMatchesNonASCIIAndResolvedSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "José 状態")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// What lsof prints in a locale that cannot print these characters.
	escaped := filepath.Join(filepath.Dir(dir), `Jos\xc3\xa9 \xe7\x8a\xb6\xe6\x85\x8b`, "x.lock")
	t.Run("escaped non-ASCII", func(t *testing.T) {
		if !InsideDir(escaped, dir) {
			t.Errorf("InsideDir(%q, %q) = false, want true", escaped, dir)
		}
	})
	t.Run("resolved symlink", func(t *testing.T) {
		linkDir := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, linkDir); err != nil {
			t.Skipf("symlink: %v", err)
		}
		inside := filepath.Join(dir, "x.lock")
		if !InsideDir(inside, linkDir) {
			t.Errorf("InsideDir(%q, %q) = false, want true", inside, linkDir)
		}
	})
}
