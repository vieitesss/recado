// Package lsof matches paths printed by lsof.
package lsof

import "strings"

// Encode escapes dir under lsof's escape rules.
func Encode(dir string) string {
	var b strings.Builder
	b.Grow(len(dir))
	for i := 0; i < len(dir); i++ {
		switch dir[i] {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			b.WriteByte(dir[i])
		}
	}
	return b.String()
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

// InsideDir matches lsof -Fn output against dir encoded using lsof's escape
// rules.
func InsideDir(path, dir string) bool {
	return PathInside(path, Encode(dir))
}
