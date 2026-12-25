package relay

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
	if got, env, ok := parseProcArgs(whole); !ok || !slices.Equal(got, []string{"recado", "relay", "rpi"}) ||
		!slices.Equal(env, []string{"HOME=/Users/x", "PATH=/bin"}) {
		t.Errorf("parseProcArgs = %q, %q, %t", got, env, ok)
	}
	if got, env, ok := parseProcArgs(buffer(1, "/bin/recado\x00recado\x00")); !ok || !slices.Equal(got, []string{"recado"}) || len(env) != 0 {
		t.Errorf("parseProcArgs without environment = %q, %q, %t", got, env, ok)
	}
	for name, data := range map[string][]byte{
		"empty":            nil,
		"no path":          buffer(1, "recado"),
		"no arguments":     buffer(0, "/bin/recado\x00recado\x00"),
		"cut short":        buffer(3, "/bin/recado\x00recado\x00relay\x00rp"),
		"cut environment":  buffer(1, "/bin/recado\x00recado\x00HOME=/Users/x"),
		"a negative count": buffer(1<<31, "/bin/recado\x00recado\x00"),
	} {
		if got, env, ok := parseProcArgs(data); ok {
			t.Errorf("%s: parseProcArgs = %q, %q, want failure", name, got, env)
		}
	}
}
