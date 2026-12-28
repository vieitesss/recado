package lifecycle

import (
	"encoding/binary"
	"slices"
	"testing"
)

func TestParseProcArgs(t *testing.T) {
	buffer := func(argc uint32, rest string) []byte {
		return append(binary.LittleEndian.AppendUint32(nil, argc), rest...)
	}
	// The executable's path, padding, three arguments, then the environment.
	whole := buffer(3, "/usr/local/bin/recado\x00\x00\x00\x00recado\x00relay\x00rpi\x00HOME=/Users/x\x00PATH=/bin\x00")
	if got, env, ok, envOK := parseProcArgs(whole); !ok || !envOK || !slices.Equal(got, []string{"recado", "relay", "rpi"}) ||
		!slices.Equal(env, []string{"HOME=/Users/x", "PATH=/bin"}) {
		t.Errorf("parseProcArgs = %q, %q, %t, %t", got, env, ok, envOK)
	}
	if got, env, ok, envOK := parseProcArgs(buffer(1, "/bin/recado\x00recado\x00")); !ok || !envOK || !slices.Equal(got, []string{"recado"}) || len(env) != 0 {
		t.Errorf("parseProcArgs without environment = %q, %q, %t, %t", got, env, ok, envOK)
	}
	// A cut or unterminated environment makes only the environment unreadable;
	// the arguments still parse.
	for _, tc := range []struct {
		name string
		data []byte
		want []string
	}{
		{
			name: "cut environment",
			data: buffer(2, "/bin/recado\x00recado\x00outbox\x00HOME=/Users/x\x00PATH=/bin"),
			want: []string{"recado", "outbox"},
		},
		{
			name: "unterminated environment",
			data: buffer(1, "/bin/recado\x00recado\x00HOME=/Users/x"),
			want: []string{"recado"},
		},
	} {
		if got, env, ok, envOK := parseProcArgs(tc.data); !ok || envOK || env != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: parseProcArgs = %q, %q, %t, %t, want %q and unreadable environment", tc.name, got, env, ok, envOK, tc.want)
		}
	}
	for name, data := range map[string][]byte{
		"empty":            nil,
		"no path":          buffer(1, "recado"),
		"no arguments":     buffer(0, "/bin/recado\x00recado\x00"),
		"cut short":        buffer(3, "/bin/recado\x00recado\x00relay\x00rp"),
		"a negative count": buffer(1<<31, "/bin/recado\x00recado\x00"),
	} {
		if got, env, ok, envOK := parseProcArgs(data); ok || envOK {
			t.Errorf("%s: parseProcArgs = %q, %q, %t, %t, want failure", name, got, env, ok, envOK)
		}
	}
}
