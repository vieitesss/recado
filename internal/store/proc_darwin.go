package store

import (
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// ProcessStartID identifies the start of process pid for as long as it runs, or
// is empty if the OS will not say. The kernel records the start time once, when
// it creates the process.
func ProcessStartID(pid int) string {
	started, ok := processStartTime(pid)
	if !ok {
		return ""
	}
	return strconv.FormatInt(started.UnixMicro(), 10)
}

func pidNamespace() string { return "" }

// darwinZombie is macOS's zombie process state, SZOMB in sys/proc.h.
const darwinZombie = 5

// processZombie reports whether pid has exited and is waiting to be reaped.
func processZombie(pid int) bool {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && proc.Proc.P_stat == darwinZombie
}

// processStartTime is when process pid started.
func processStartTime(pid int) (time.Time, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return time.Time{}, false
	}
	at := proc.Proc.P_starttime
	return time.Unix(at.Sec, int64(at.Usec)*1000), true
}
