package relay

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

func processUID(pid int) (int, bool) {
	info, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(stat.Uid), true
}

func processArgs(pid int) ([]string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), true
}

// holdsLock reports whether process pid holds the exclusive flock on lockPath,
// not merely has the file open.
func holdsLock(pid int, lockPath string) bool {
	want, err := os.Stat(lockPath)
	if err != nil {
		return false
	}
	proc := "/proc/" + strconv.Itoa(pid)
	fds, err := os.ReadDir(proc + "/fd")
	if err != nil {
		return false
	}
	for _, fd := range fds {
		info, err := os.Stat(proc + "/fd/" + fd.Name())
		if err != nil || !os.SameFile(info, want) {
			continue
		}
		data, err := os.ReadFile(proc + "/fdinfo/" + fd.Name())
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(line, "lock:") && strings.Contains(line, " FLOCK ") && strings.Contains(line, " WRITE ") {
				return true
			}
		}
	}
	return false
}

// lockOpeners returns the processes that may have lockPath open: here all of
// them, since holdsLock is cheap enough to ask of each.
func lockOpeners(string) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
