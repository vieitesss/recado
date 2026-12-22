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
	whole := buffer(3, "/usr/local/bin/recado\x00\x00\x00\x00recado\x00relay\x00rpi\x00HOME=/Users/x\x00")
	if got, ok := parseProcArgs(whole); !ok || !slices.Equal(got, []string{"recado", "relay", "rpi"}) {
		t.Errorf("parseProcArgs = %q, %t", got, ok)
	}
	for name, data := range map[string][]byte{
		"empty":            nil,
		"no path":          buffer(1, "recado"),
		"no arguments":     buffer(0, "/bin/recado\x00recado\x00"),
		"cut short":        buffer(3, "/bin/recado\x00recado\x00relay\x00rp"),
		"a negative count": buffer(1<<31, "/bin/recado\x00recado\x00"),
	} {
		if got, ok := parseProcArgs(data); ok {
			t.Errorf("%s: parseProcArgs = %q, want failure", name, got)
		}
	}
}
