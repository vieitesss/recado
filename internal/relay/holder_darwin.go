package relay

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// lsof ships with macOS.
const lsof = "/usr/sbin/lsof"

func processUID(pid int) (int, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, false
	}
	return int(proc.Eproc.Ucred.Uid), true
}

func processArgs(pid int) ([]string, bool) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, false
	}
	return parseProcArgs(data)
}

// holdsLock reports whether process pid has lockPath open. macOS does not say
// which of a file's openers holds its flock, so the caller's other checks (the
// lock is held, the command is this machine's relay, and only one process is
// all that) stand in for it.
func holdsLock(pid int, lockPath string) bool {
	pids, err := lockOpeners(lockPath)
	return err == nil && slices.Contains(pids, pid)
}

// lockOpeners returns the processes that have lockPath open.
func lockOpeners(lockPath string) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, lsof, "-t", "--", lockPath).Output()
	// lsof exits 1 when no process has the file open.
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return nil, err
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			return nil, err
		}
		pids = append(pids, pid)
	}
	return pids, nil
}
