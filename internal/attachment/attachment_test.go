package attachment

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string, data []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadValidatesFiles(t *testing.T) {
	dir := t.TempDir()
	unreadable := write(t, filepath.Join(dir, "secret.txt"), []byte("secret\n"), 0o000)
	folder := filepath.Join(dir, "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	big := write(t, filepath.Join(dir, "big.bin"), bytes.Repeat([]byte("x"), MaxBytes+1), 0o644)
	limit := write(t, filepath.Join(dir, "limit.bin"), bytes.Repeat([]byte("x"), MaxBytes), 0o644)
	small := write(t, filepath.Join(dir, "small.txt"), []byte("small\n"), 0o644)

	cases := []struct {
		name string
		file string
		skip bool
		want string
	}{
		{"missing", filepath.Join(dir, "absent.txt"), false, "absent.txt"},
		{"unreadable", unreadable, os.Geteuid() == 0, "secret.txt"},
		{"directory", folder, false, "folder is not a regular file"},
		{"oversize", big, false, "5 MB limit"},
		{"combined oversize", small + "\x00" + limit, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip {
				t.Skip("root can read mode 000 files")
			}
			var paths []string
			if tc.name == "combined oversize" {
				paths = []string{small, limit}
				tc.want = "5 MB limit"
			} else {
				paths = []string{tc.file}
			}
			_, err := Read(paths, dir)
			if err == nil {
				t.Fatalf("Read succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want containing %q", err, tc.want)
			}
		})
	}

	t.Run("exactly the limit is accepted", func(t *testing.T) {
		got, err := Read([]string{limit}, dir)
		if err != nil {
			t.Fatalf("Read at limit: %v", err)
		}
		if len(got) != 1 || len(got[0].Data) != MaxBytes || got[0].Name != "limit.bin" {
			t.Fatalf("Read at limit = %+v", got)
		}
	})
}

func TestReadResolvesRelativePathsAndNames(t *testing.T) {
	base := t.TempDir()
	relative := write(t, filepath.Join(base, "notes.md"), []byte("relative\n"), 0o644)
	absolute := write(t, filepath.Join(t.TempDir(), "report.md"), []byte{0, 1, 2, 255, '\n'}, 0o644)
	other := write(t, filepath.Join(t.TempDir(), "report.md"), []byte("other\n"), 0o644)

	got, err := Read([]string{"notes.md", absolute, other}, base)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("Read returned %d attachments, want 3", len(got))
	}
	if got[0].Passed != "notes.md" || got[0].Path != relative || got[0].Name != "notes.md" || string(got[0].Data) != "relative\n" {
		t.Fatalf("relative attachment = %+v", got[0])
	}
	if got[1].Path != absolute || got[1].Name != "report.md" || !bytes.Equal(got[1].Data, []byte{0, 1, 2, 255, '\n'}) {
		t.Fatalf("absolute attachment = %+v", got[1])
	}
	if got[2].Name != "report-2.md" {
		t.Fatalf("duplicate basename = %q, want report-2.md", got[2].Name)
	}
}

func TestUniqueAttachmentNameIsCaseInsensitive(t *testing.T) {
	used := map[string]bool{}
	got := []string{
		uniqueAttachmentName("Report.md", used),
	}
	used[strings.ToLower(got[0])] = true
	got = append(got, uniqueAttachmentName("report.md", used))
	used[strings.ToLower(got[1])] = true
	got = append(got, uniqueAttachmentName("REPORT.md", used))
	want := []string{"Report.md", "report-2.md", "REPORT-3.md"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("names = %v, want %v", got, want)
		}
	}
}
