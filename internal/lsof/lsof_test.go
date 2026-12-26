package lsof

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDecodeUndoesLsofEscapes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		want  string
	}{
		{name: "plain", field: "/tmp/x", want: "/tmp/x"},
		{name: "backslash", field: `/tmp/a\\b`, want: `/tmp/a\b`},
		{name: "newline", field: `/tmp/a\nb`, want: "/tmp/a\nb"},
		{name: "carriage return", field: `/tmp/a\rb`, want: "/tmp/a\rb"},
		{name: "tab", field: `/tmp/a\tb`, want: "/tmp/a\tb"},
		{name: "backspace", field: `/tmp/a\bb`, want: "/tmp/a\bb"},
		{name: "form feed", field: `/tmp/a\fb`, want: "/tmp/a\fb"},
		{name: "utf8 bytes", field: `/tmp/\xc3\xa9`, want: "/tmp/é"},
		{name: "uppercase hex", field: `/tmp/\x41`, want: "/tmp/A"},
		{name: "caret control", field: `/tmp/^A`, want: "/tmp/\x01"},
		{name: "caret delete", field: `/tmp/^?`, want: "/tmp/\x7f"},
		{name: "literal trailing caret", field: `/tmp/^`, want: `/tmp/^`},
		{name: "literal lowercase caret", field: `/tmp/^a`, want: `/tmp/^a`},
		{name: "escaped backslash hex", field: `\\x41`, want: `\x41`},
		{name: "unknown hex", field: `\xZZ`, want: `\xZZ`},
		{name: "trailing backslash", field: `abc\`, want: `abc\`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decode(tc.field); got != tc.want {
				t.Errorf("Decode(%q) = %q, want %q", tc.field, got, tc.want)
			}
		})
	}
}

func TestFormsKeepsPrintedAndDecodedNames(t *testing.T) {
	forms := Forms(`/tmp/^A/x`)
	for _, want := range []string{"/tmp/^A/x", "/tmp/\x01/x"} {
		if !slices.Contains(forms, want) {
			t.Errorf("Forms = %q, want it to include %q", forms, want)
		}
	}
	if got := Forms("/tmp/plain"); !slices.Equal(got, []string{"/tmp/plain"}) {
		t.Errorf("Forms of a plain name = %q, want only the name", got)
	}
}

func TestSameFileMatchesEscapedAndPrintedNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "José 状態")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	escaped := filepath.Join(filepath.Dir(dir), `Jos\xc3\xa9 \xe7\x8a\xb6\xe6\x85\x8b`, "x.lock")
	if !SameFile(escaped, info) {
		t.Errorf("SameFile(%q) = false, want true", escaped)
	}

	caretDir := t.TempDir()
	caretPath := filepath.Join(caretDir, "^A.lock")
	if err := os.WriteFile(caretPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	caretInfo, err := os.Stat(caretPath)
	if err != nil {
		t.Fatal(err)
	}
	if !SameFile(caretPath, caretInfo) {
		t.Error("SameFile of a literal caret name = false, want true")
	}
	controlPath := filepath.Join(caretDir, "\x01.lock")
	if err := os.WriteFile(controlPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	controlInfo, err := os.Stat(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !SameFile(filepath.Join(caretDir, "^A.lock"), controlInfo) {
		t.Error("SameFile of a caret-escaped control name = false, want true")
	}

	realDir := t.TempDir()
	realPath := filepath.Join(realDir, "x.lock")
	if err := os.WriteFile(realPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	linkedInfo, err := os.Stat(filepath.Join(link, "x.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !SameFile(realPath, linkedInfo) {
		t.Error("SameFile through a symlinked path = false, want true")
	}
}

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
	t.Run("literal caret", func(t *testing.T) {
		caretDir := filepath.Join(t.TempDir(), "^A")
		inside := filepath.Join(caretDir, "x.lock")
		if !InsideDir(inside, caretDir) {
			t.Errorf("InsideDir(%q, %q) = false, want true", inside, caretDir)
		}
	})
}
