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

// processObservation is what one read of /proc/PID/stat says about a process.
// The zero value means the file could not be read or parsed.
type processObservation struct {
	zombie   bool
	ticks    uint64
	hasTicks bool
}

// observeProcess reads /proc/PID/stat once for both the state and the start.
func observeProcess(pid int) processObservation {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return processObservation{}
	}
	return parseProcStat(string(data))
}

// startID is the boot and the ticks since it: unlike a wall-clock time, neither
// moves when the clock is stepped.
func (o processObservation) startID() string {
	if !o.hasTicks || bootID() == "" {
		return ""
	}
	return bootID() + ":" + strconv.FormatUint(o.ticks, 10)
}

// startTime is when the process started, by the clock as it is set now and to
// about a second.
func (o processObservation) startTime() (time.Time, bool) {
	if !o.hasTicks {
		return time.Time{}, false
	}
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return time.Time{}, false
	}
	age := time.Duration(info.Uptime)*time.Second - time.Duration(o.ticks)*(time.Second/userHZ)
	return time.Now().Add(-age), true
}

// ProcessStartID identifies the start of process pid for as long as it runs, or
// is empty if the OS will not say. The kernel records the start time once, when
// it creates the process.
func ProcessStartID(pid int) string { return observeProcess(pid).startID() }

// processStartTime is when process pid started.
func processStartTime(pid int) (time.Time, bool) { return observeProcess(pid).startTime() }

func processZombie(pid int) bool { return observeProcess(pid).zombie }

// parseProcStat parses one /proc/PID/stat line: whether it is a zombie and its
// starttime. The 2nd field is the command name in parentheses, which may itself
// hold spaces and parentheses, so fields are counted from the last ")".
func parseProcStat(stat string) processObservation {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return processObservation{}
	}
	fields := strings.Fields(stat[end+1:]) // fields[0] is the 3rd field
	obs := processObservation{zombie: fieldsZombie(fields)}
	if len(fields) < 20 {
		return obs
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err == nil {
		obs.ticks, obs.hasTicks = ticks, true
	}
	return obs
}

func parseZombie(stat string) bool {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return false
	}
	return fieldsZombie(strings.Fields(stat[end+1:]))
}

func fieldsZombie(fields []string) bool {
	if len(fields) <= 17 || (fields[0] != "Z" && fields[0] != "X") {
		return false
	}
	// A thread group leader whose main thread ended shows state Z while its
	// other threads still run; it is a zombie only when no thread is left.
	threads, err := strconv.Atoi(fields[17])
	return err == nil && threads == 1
}

// parseStartTicks returns the starttime field, the 22nd, of a /proc/PID/stat
// line.
func parseStartTicks(stat string) (uint64, bool) {
	obs := parseProcStat(stat)
	return obs.ticks, obs.hasTicks
}
