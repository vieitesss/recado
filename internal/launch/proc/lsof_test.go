package proc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseLsofCWDMatchesEscapedPathAndResolvedSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "José 状態")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	escaped := filepath.Join(filepath.Dir(dir), `Jos\xc3\xa9 \xe7\x8a\xb6\xe6\x85\x8b`, "x.lock")
	raw := "p42\nn" + escaped + "\np43\nn/elsewhere/x.lock\n"
	got := parseLsofCWD(raw, dir)
	if !got[42] || got[43] {
		t.Errorf("parseLsofCWD = %v, want only pid 42", got)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	inside := filepath.Join(dir, "x.lock")
	got = parseLsofCWD("p7\nn"+inside+"\n", link)
	if !got[7] {
		t.Errorf("parseLsofCWD through symlink = %v, want pid 7", got)
	}
}
