// Package lsof matches paths printed by lsof.
package lsof

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Decode returns a path field printed by lsof with its escapes undone: the
// backslash escapes \\, \n, \r, \t, \b, \f and \xNN, and the caret notation ^X
// for control characters. Anything it does not recognize is left as printed.
func Decode(field string) string {
	if !strings.ContainsAny(field, `\^`) {
		return field
	}
	var b strings.Builder
	b.Grow(len(field))
	for i := 0; i < len(field); i++ {
		c := field[i]
		if c == '\\' && i+1 < len(field) {
			if decoded, ok := decodeBackslash(field[i+1]); ok {
				b.WriteByte(decoded)
				i++
				continue
			}
			if field[i+1] == 'x' && i+3 < len(field) {
				hi, hiOK := unhex(field[i+2])
				lo, loOK := unhex(field[i+3])
				if hiOK && loOK {
					b.WriteByte(hi<<4 | lo)
					i += 3
					continue
				}
			}
		}
		if c == '^' && i+1 < len(field) {
			if decoded, ok := decodeCaret(field[i+1]); ok {
				b.WriteByte(decoded)
				i++
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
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

// Forms returns the forms under which a field printed by lsof may name a
// real path: the field as printed and its decoding. A caret is also a plain
// path character, so the printed form is kept as well as the control byte.
func Forms(field string) []string {
	decoded := Decode(field)
	if decoded == field {
		return []string{field}
	}
	return []string{field, decoded}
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
// below it, in either printed or decoded form, and resolving symlinks such as
// /var for /private/var.
func InsideDir(field, dir string) bool {
	dirs := dirsToMatch(dir)
	for _, name := range Forms(field) {
		if insideAny(name, dirs) {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(name); err == nil && insideAny(resolved, dirs) {
			return true
		}
	}
	return false
}

func dirsToMatch(dir string) []string {
	if dir == "" {
		return nil
	}
	dirs := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		dirs = append(dirs, resolved)
	}
	return dirs
}

func insideAny(path string, dirs []string) bool {
	for _, dir := range dirs {
		if PathInside(path, dir) {
			return true
		}
	}
	return false
}

// SameFile reports whether a path field printed by lsof names the file want,
// in either printed or decoded form and after resolving symlinks.
func SameFile(field string, want fs.FileInfo) bool {
	for _, name := range Forms(field) {
		if info, err := os.Stat(name); err == nil && os.SameFile(info, want) {
			return true
		}
	}
	return false
}
