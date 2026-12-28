package lifecycle

import (
	"bytes"
	"encoding/binary"
)

// parseProcArgs returns the arguments and environment in a macOS
// kern.procargs2 buffer: argc, the executable's path, NUL padding, then argc
// NUL-terminated arguments and the NUL-terminated environment. ok reports
// whether the arguments parsed; envOK also reports whether the environment was
// whole. A cut environment leaves ok true, env nil and envOK false.
func parseProcArgs(data []byte) (args, env []string, ok, envOK bool) {
	if len(data) < 4 {
		return nil, nil, false, false
	}
	argc := int(int32(binary.LittleEndian.Uint32(data))) // every Mac is little-endian
	_, rest, found := bytes.Cut(data[4:], []byte{0})
	if !found || argc <= 0 {
		return nil, nil, false, false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for range argc {
		arg, after, found := bytes.Cut(rest, []byte{0})
		if !found {
			return nil, nil, false, false
		}
		args, rest = append(args, string(arg)), after
	}
	for len(rest) > 0 {
		item, after, found := bytes.Cut(rest, []byte{0})
		if !found {
			return args, nil, true, false
		}
		if len(item) > 0 {
			env = append(env, string(item))
		}
		rest = after
	}
	return args, env, true, true
}
