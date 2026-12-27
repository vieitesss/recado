package machines

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSSHHosts(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		want []Host
	}{
		{
			name: "quoted dotted name",
			file: "[machines.\"my.box\"]\nkind = \"ssh\"\ntarget = \"box\"\n",
			want: []Host{{Name: "my.box", Kind: "ssh", Target: "box"}},
		},
		{
			name: "byte order mark and file order",
			file: "\ufeff[machines.z]\nkind = \"ssh\"\ntarget = \"first\"\n" +
				"[machines.a]\nkind = \"ssh\"\ntarget = \"second\"\n",
			want: []Host{
				{Name: "z", Kind: "ssh", Target: "first"},
				{Name: "a", Kind: "ssh", Target: "second"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			if err := os.Mkdir(filepath.Join(dir, "recado"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "recado", "machines.toml"), []byte(tc.file), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := SSHHosts()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SSHHosts() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
