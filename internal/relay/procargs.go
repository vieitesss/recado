package relay

import (
	"bytes"
	"encoding/binary"
)

// parseProcArgs returns the arguments in a macOS kern.procargs2 buffer: argc,
// the executable's path, NUL padding, then argc NUL-terminated arguments and
// the environment.
func parseProcArgs(data []byte) ([]string, bool) {
	if len(data) < 4 {
		return nil, false
	}
	argc := int(int32(binary.LittleEndian.Uint32(data))) // every Mac is little-endian
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || argc <= 0 {
		return nil, false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	var args []string
	for range argc {
		arg, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, false
		}
		args, rest = append(args, string(arg)), after
	}
	return args, true
}
