package store

import (
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// processObservation is what one look at a process by the OS says about it.
// The zero value means the OS would not say.
type processObservation struct {
	zombie     bool
	started    time.Time
	hasStarted bool
}

// darwinZombie is macOS's zombie process state, SZOMB in sys/proc.h.
const darwinZombie = 5

// observeProcess reads the process once for both the state and the start.
func observeProcess(pid int) processObservation {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return processObservation{}
	}
	at := proc.Proc.P_starttime
	return processObservation{
		zombie:     proc.Proc.P_stat == darwinZombie,
		started:    time.Unix(at.Sec, int64(at.Usec)*1000),
		hasStarted: true,
	}
}

func (o processObservation) startID() string {
	if !o.hasStarted {
		return ""
	}
	return strconv.FormatInt(o.started.UnixMicro(), 10)
}

func (o processObservation) startTime() (time.Time, bool) {
	return o.started, o.hasStarted
}

// ProcessStartID identifies the start of process pid for as long as it runs, or
// is empty if the OS will not say. The kernel records the start time once, when
// it creates the process.
func ProcessStartID(pid int) string { return observeProcess(pid).startID() }

func pidNamespace() string { return "" }

// processStartTime is when process pid started.
func processStartTime(pid int) (time.Time, bool) { return observeProcess(pid).startTime() }

// processZombie reports whether pid has exited and is waiting to be reaped.
func processZombie(pid int) bool { return observeProcess(pid).zombie }
