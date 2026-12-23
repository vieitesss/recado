package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type countedFile struct {
	*os.File
	read int
}

func (c *countedFile) ReadAt(p []byte, off int64) (int, error) {
	c.read += len(p)
	return c.File.ReadAt(p, off)
}

func TestTrimTailReadsOnlyTheEndOfTheFile(t *testing.T) {
	whole := strings.Repeat(strings.Repeat("a", 100)+"\n", 1000)
	long := strings.Repeat("x", 3*tailRead+1)
	for _, c := range []struct{ name, data, want string }{
		{"empty", "", ""},
		{"ends in a newline", whole, whole},
		{"torn last line", whole + `{"id":`, whole},
		{"torn line longer than one read", whole + long, whole},
		{"newline first in its read", whole + long[:tailRead-1], whole},
		{"one torn line", `{"id":`, ""},
		{"one torn line longer than one read", long, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "records.jsonl")
			if err := os.WriteFile(path, []byte(c.data), FileMode); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			counted := &countedFile{File: f}
			if err := TrimTail(counted); err != nil {
				t.Fatal(err)
			}
			if most := len(c.data) - len(c.want) + tailRead; counted.read > most {
				t.Errorf("read %d of %d bytes, want at most %d", counted.read, len(c.data), most)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("TrimTail left %d bytes, want %d", len(got), len(c.want))
			}
		})
	}
}
