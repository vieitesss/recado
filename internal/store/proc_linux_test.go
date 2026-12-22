package store

import "testing"

func TestParseStartTicksSkipsACommandNameWithParenthesesAndSpaces(t *testing.T) {
	// A /proc/PID/stat line of a process whose command name is "a) (b c". The
	// 22nd field, starttime, is 987654.
	const line = "4242 (a) (b c) S 1 4242 4242 0 -1 4194304 101 0 0 0 7 3 0 0 20 0 1 0 987654 2342912 224 18446744073709551615 1 1 0 0 0 0\n"

	ticks, ok := parseStartTicks(line)
	if !ok || ticks != 987654 {
		t.Errorf("parseStartTicks = %d, %v; want 987654", ticks, ok)
	}
}
