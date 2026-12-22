package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type countedReader struct {
	r    *bytes.Reader
	read int
}

func (c *countedReader) ReadAt(p []byte, off int64) (int, error) {
	c.read += len(p)
	return c.r.ReadAt(p, off)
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
			r := &countedReader{r: bytes.NewReader([]byte(c.data))}
			end, err := lastLineEnd(r, int64(len(c.data)))
			if err != nil {
				t.Fatal(err)
			}
			if end != int64(len(c.want)) {
				t.Errorf("lastLineEnd = %d, want %d", end, len(c.want))
			}
			if most := len(c.data) - len(c.want) + tailRead; r.read > most {
				t.Errorf("read %d of %d bytes, want at most %d", r.read, len(c.data), most)
			}

			path := filepath.Join(t.TempDir(), "records.jsonl")
			if err := os.WriteFile(path, []byte(c.data), FileMode); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := TrimTail(f); err != nil {
				t.Fatal(err)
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
