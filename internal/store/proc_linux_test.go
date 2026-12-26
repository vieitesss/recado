package store

import (
	"os"
	"strings"
	"testing"
)

func TestProcessStartIsTheBootAndTheTicksSinceIt(t *testing.T) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	// The test binary's name holds no space, so starttime is simply the 22nd field.
	want := strings.TrimSpace(string(boot)) + ":" + strings.Fields(string(stat))[21]

	if got := ProcessStartID(os.Getpid()); got != want {
		t.Errorf("ProcessStartID = %q, want %q", got, want)
	}
}

func TestParseStartTicksSkipsACommandNameWithParenthesesAndSpaces(t *testing.T) {
	// A /proc/PID/stat line of a process whose command name is "a) (b c". The
	// 22nd field, starttime, is 987654.
	const line = "4242 (a) (b c) S 1 4242 4242 0 -1 4194304 101 0 0 0 7 3 0 0 20 0 1 0 987654 2342912 224 18446744073709551615 1 1 0 0 0 0\n"

	ticks, ok := parseStartTicks(line)
	if !ok || ticks != 987654 {
		t.Errorf("parseStartTicks = %d, %v; want 987654", ticks, ok)
	}
}

func TestParseZombieOnlyWithNoOtherThreadLeft(t *testing.T) {
	// Real /proc/PID/stat lines: a process waiting to be reaped has one
	// thread, while a group leader whose main thread ended beside five
	// others still shows state Z with six threads.
	const reapedZombie = "1608501 (python3) Z 1608493 1608397 1608397 0 -1 4227148 58 0 0 0 0 0 0 0 20 0 1 0 18981225 0 0 18446744073709551615 0 0 0 0 0 0 0 16781312 2 1 0 0 17 14 0 0 0 0 0 0 0 0 0 0 0 0 0"
	const leaderWithThreads = "1608483 (zmod) Z 1608476 1608397 1608397 0 -1 4227084 312 0 0 0 0 0 0 0 20 0 6 0 18981223 0 0 18446744073709551615 0 0 0 0 0 0 0 0 2143420159 0 0 0 17 13 0 0 0 0 0 0 0 0 0 0 0 0 0"

	if !parseZombie(reapedZombie) {
		t.Error("parseZombie(reaped zombie) = false, want true")
	}
	if parseZombie(leaderWithThreads) {
		t.Error("parseZombie(leader with other threads) = true, want false")
	}
}
