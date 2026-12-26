package store

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// userHZ is the unit of the times /proc reports: USER_HZ, 100 on every
// architecture Go runs Linux on.
const userHZ = 100

var bootID = sync.OnceValue(func() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
})

var currentPIDNamespace = sync.OnceValue(func() string {
	link, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(link)
})

func pidNamespace() string { return currentPIDNamespace() }

// ProcessStartID identifies the start of process pid for as long as it runs, or
// is empty if the OS will not say. It is the boot and the ticks since it: unlike
// a wall-clock time, neither moves when the clock is stepped.
func ProcessStartID(pid int) string {
	ticks, ok := startTicks(pid)
	if !ok || bootID() == "" {
		return ""
	}
	return bootID() + ":" + strconv.FormatUint(ticks, 10)
}

// processStartTime is when process pid started, by the clock as it is set now
// and to about a second.
func processStartTime(pid int) (time.Time, bool) {
	ticks, ok := startTicks(pid)
	if !ok {
		return time.Time{}, false
	}
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return time.Time{}, false
	}
	age := time.Duration(info.Uptime)*time.Second - time.Duration(ticks)*(time.Second/userHZ)
	return time.Now().Add(-age), true
}

func startTicks(pid int) (uint64, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	return parseStartTicks(string(data))
}

func processZombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	return parseZombie(string(data))
}

func parseZombie(stat string) bool {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(stat[end+1:]) // fields[0] is the state, the 3rd field
	if len(fields) <= 17 || (fields[0] != "Z" && fields[0] != "X") {
		return false
	}
	// A thread group leader whose main thread ended shows state Z while its
	// other threads still run; it is a zombie only when no thread is left.
	threads, err := strconv.Atoi(fields[17])
	return err == nil && threads == 1
}

// parseStartTicks returns the starttime field, the 22nd, of a /proc/PID/stat
// line. The 2nd is the command name in parentheses, which may itself hold spaces
// and parentheses, so fields are counted from the last ")".
func parseStartTicks(stat string) (uint64, bool) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(stat[end+1:]) // fields[0] is the 3rd
	if len(fields) < 20 {
		return 0, false
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	return ticks, err == nil
}
