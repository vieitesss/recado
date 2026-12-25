package relay

import (
	"bytes"
	"encoding/binary"
)

// parseProcArgs returns the arguments and environment in a macOS
// kern.procargs2 buffer: argc, the executable's path, NUL padding, then argc
// NUL-terminated arguments and the NUL-terminated environment.
func parseProcArgs(data []byte) ([]string, []string, bool) {
	if len(data) < 4 {
		return nil, nil, false
	}
	argc := int(int32(binary.LittleEndian.Uint32(data))) // every Mac is little-endian
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || argc <= 0 {
		return nil, nil, false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	var args []string
	for range argc {
		arg, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, nil, false
		}
		args, rest = append(args, string(arg)), after
	}
	var env []string
	for len(rest) > 0 {
		item, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, nil, false
		}
		if len(item) > 0 {
			env = append(env, string(item))
		}
		rest = after
	}
	return args, env, true
}
