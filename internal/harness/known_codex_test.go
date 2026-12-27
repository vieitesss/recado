package harness

import (
	"testing"

	"github.com/vieitesss/recado/internal/addr"
)

const identityCodexOther = "01900000-0000-7000-8000-0000abcdef12"

func TestWhoamiKnownCodexThreadWinsOverLauncherAddress(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     []string
		known   map[string]bool
		want    addr.Address
		wantErr bool
	}{
		{
			name:  "known thread wins over launcher",
			env:   []string{"RECADO_ADDR=outer", "CODEX_THREAD_ID=" + identityCodex},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local(identityCodexID),
		},
		{
			name:  "unknown thread leaves launcher",
			env:   []string{"RECADO_ADDR=outer", "CODEX_THREAD_ID=" + identityCodex},
			known: map[string]bool{},
			want:  addr.Local("outer"),
		},
		{
			name:  "known session id alone leaves launcher",
			env:   []string{"RECADO_ADDR=outer", "CODEX_SESSION_ID=" + identityCodex},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local("outer"),
		},
		{
			name:  "known thread wins over a different known session id",
			env:   []string{"RECADO_ADDR=outer", "CODEX_THREAD_ID=" + identityCodex, "CODEX_SESSION_ID=" + identityCodexOther},
			known: map[string]bool{identityCodexID: true, "abcdef12": true},
			want:  addr.Local(identityCodexID),
		},
		{
			name:  "known thread without launcher keeps native answer",
			env:   []string{"CODEX_THREAD_ID=" + identityCodex},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local(identityCodexID),
		},
		{
			name:  "blank thread leaves launcher",
			env:   []string{"RECADO_ADDR=outer", "CODEX_THREAD_ID=   "},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local("outer"),
		},
		{
			name:  "invalid thread leaves launcher",
			env:   []string{"RECADO_ADDR=outer", "CODEX_THREAD_ID=!!!"},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local("outer"),
		},
		{
			name:    "malformed launcher with no known thread still errors",
			env:     []string{"RECADO_ADDR=Nope!", "CODEX_THREAD_ID=" + identityCodex},
			known:   map[string]bool{},
			wantErr: true,
		},
		{
			name:  "malformed launcher is overridden by known thread",
			env:   []string{"RECADO_ADDR=Nope!", "CODEX_THREAD_ID=" + identityCodex},
			known: map[string]bool{identityCodexID: true},
			want:  addr.Local(identityCodexID),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (Identity{
				Harnesses: Default(),
				Env:       tc.env,
				KnownAgent: func(id string) bool {
					return tc.known[id]
				},
			}).Whoami()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Whoami() = %v, %v; want an error", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("Whoami() = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
