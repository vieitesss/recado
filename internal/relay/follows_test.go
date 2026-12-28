package relay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSameDirRejectsRelativeProcessDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	if sameDir("state", "state") {
		t.Error("sameDir accepted a relative directory from another process")
	}
	if !sameDir(filepath.Join(dir, "state"), "state") {
		t.Error("sameDir rejected an absolute process directory matching setup's relative root")
	}
}
