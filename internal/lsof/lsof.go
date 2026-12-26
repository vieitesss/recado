// Package lsof matches paths printed by lsof.
package lsof

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// matchPrintedPrefix returns the index in printed just after matching want, or
// -1 when printed cannot be lsof's printing of a path starting with want. lsof
// always prints a backslash as \\, so a backslash escape has one meaning. A
// caret is ambiguous: ^A is either byte 0x01 or a plain ^ followed by A, and
// the wanted byte decides which.
func matchPrintedPrefix(printed, want string) int {
	i := 0
	for j := 0; j < len(want); j++ {
		if i >= len(printed) {
			return -1
		}
		next, ok := matchPrintedByte(printed, i, want[j])
		if !ok {
			return -1
		}
		i = next
	}
	return i
}

func matchPrintedByte(printed string, i int, want byte) (int, bool) {
	switch printed[i] {
	case '\\':
		b, n, ok := backslashEscape(printed, i)
		if !ok || b != want {
			return 0, false
		}
		return i + n, true
	case '^':
		if want == '^' {
			return i + 1, true
		}
		if i+1 < len(printed) {
			if b, ok := decodeCaret(printed[i+1]); ok && b == want {
				return i + 2, true
			}
		}
		return 0, false
	default:
		if printed[i] != want {
			return 0, false
		}
		return i + 1, true
	}
}

// backslashEscape returns the byte and length of the lsof escape at s[i],
// which is a backslash.
func backslashEscape(s string, i int) (byte, int, bool) {
	if i+1 >= len(s) {
		return 0, 0, false
	}
	if decoded, ok := decodeBackslash(s[i+1]); ok {
		return decoded, 2, true
	}
	if s[i+1] == 'x' && i+3 < len(s) {
		hi, hiOK := unhex(s[i+2])
		lo, loOK := unhex(s[i+3])
		if hiOK && loOK {
			return hi<<4 | lo, 4, true
		}
	}
	return 0, 0, false
}

func decodeBackslash(c byte) (byte, bool) {
	switch c {
	case '\\':
		return '\\', true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'b':
		return '\b', true
	case 'f':
		return '\f', true
	default:
		return 0, false
	}
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func decodeCaret(c byte) (byte, bool) {
	switch {
	case c >= '@' && c <= '_':
		return c - '@', true
	case c == '?':
		return 0x7f, true
	default:
		return 0, false
	}
}

// undoBackslashes decodes only the backslash escapes in a name printed by
// lsof, leaving carets as printed. It reports false for a backslash that is
// not a complete lsof escape.
func undoBackslashes(field string) (string, bool) {
	if !strings.Contains(field, `\`) {
		return field, true
	}
	var b strings.Builder
	b.Grow(len(field))
	for i := 0; i < len(field); {
		if field[i] != '\\' {
			b.WriteByte(field[i])
			i++
			continue
		}
		decoded, n, ok := backslashEscape(field, i)
		if !ok {
			return "", false
		}
		b.WriteByte(decoded)
		i += n
	}
	return b.String(), true
}

func printedMatches(printed, wanted string) bool {
	i := matchPrintedPrefix(printed, wanted)
	return i >= 0 && i == len(printed)
}

// printedInside reports whether printed names dir or a path below it.
func printedInside(printed, dir string) bool {
	i := matchPrintedPrefix(printed, dir)
	if i < 0 {
		return false
	}
	return i == len(printed) || printed[i] == '/' || strings.HasSuffix(dir, "/")
}

// PathInside reports whether path is dir or below it.
func PathInside(path, dir string) bool {
	if dir == "" {
		return false
	}
	if dir == "/" {
		return strings.HasPrefix(path, "/")
	}
	dir = strings.TrimRight(dir, "/")
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// InsideDir reports whether a path field printed by lsof names dir or a path
// below it, matching the directory as given and with symlinks resolved.
func InsideDir(field, dir string) bool {
	if dir == "" {
		return false
	}
	for _, d := range dirsToMatch(dir) {
		if printedInside(field, d) {
			return true
		}
	}
	return false
}

func dirsToMatch(dir string) []string {
	dirs := []string{trimDir(dir)}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = trimDir(resolved)
		if resolved != dirs[0] {
			dirs = append(dirs, resolved)
		}
	}
	return dirs
}

func trimDir(dir string) string {
	dir = strings.TrimRight(dir, "/")
	if dir == "" {
		return "/"
	}
	return dir
}

// SameFile reports whether a path field printed by lsof names the file want
// at path, comparing path as given and with symlinks resolved, and falling
// back to os.Stat for paths that differ in letter case on macOS.
func SameFile(field, path string, want fs.FileInfo) bool {
	if printedMatches(field, path) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path && printedMatches(field, resolved) {
		return true
	}
	name, ok := undoBackslashes(field)
	if !ok {
		return false
	}
	info, err := os.Stat(name)
	return err == nil && os.SameFile(info, want)
}
