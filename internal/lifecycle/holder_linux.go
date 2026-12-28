package lifecycle

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func ProcessUID(pid int) (int, bool) {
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

func ProcessArgs(pid int) ([]string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), true
}

func ProcessEnv(pid int) ([]string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return nil, false
	}
	if len(data) == 0 {
		return nil, true
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), true
}

// threadsStopped reports whether every thread of process pid is stopped, as by
// SIGSTOP. It looks twice: a thread may be created while the first look reads.
func threadsStopped(pid int) (bool, error) {
	tasks := "/proc/" + strconv.Itoa(pid) + "/task"
	for range 2 {
		threads, err := os.ReadDir(tasks)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, thread := range threads {
			data, err := os.ReadFile(tasks + "/" + thread.Name() + "/stat")
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue // ended since it was listed
			}
			if err != nil {
				return false, err
			}
			// The state follows the command, which is in parentheses.
			if !bytes.HasPrefix(data[bytes.LastIndexByte(data, ')')+1:], []byte(" T ")) {
				return false, nil
			}
		}
	}
	return true, nil
}

// HoldsLock reports whether process pid holds the exclusive flock on lockPath,
// not merely has the file open.
func HoldsLock(pid int, lockPath string) bool {
	held, err := HoldsAnyLock(pid, []string{lockPath})
	return held && err == nil
}

// HoldsAnyLock reports whether process pid holds the exclusive flock on any of
// paths. A path that does not exist is not held.
func HoldsAnyLock(pid int, paths []string) (bool, error) {
	var wanted []fs.FileInfo
	for _, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		wanted = append(wanted, info)
	}
	proc := "/proc/" + strconv.Itoa(pid)
	fds, err := os.ReadDir(proc + "/fd")
	if err != nil {
		return false, err
	}
	for _, fd := range fds {
		info, err := os.Stat(proc + "/fd/" + fd.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue // closed since it was listed
		}
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(wanted, func(want fs.FileInfo) bool { return os.SameFile(info, want) }) {
			continue
		}
		data, err := os.ReadFile(proc + "/fdinfo/" + fd.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		for line := range strings.Lines(string(data)) {
			if strings.HasPrefix(line, "lock:") && strings.Contains(line, " FLOCK ") && strings.Contains(line, " WRITE ") {
				return true, nil
			}
		}
	}
	return false, nil
}

// lockOpeners returns the processes that may have lockPath open: here all of
// them, since holdsLock is cheap enough to ask of each.
func lockOpeners(string) ([]int, error) {
	return ProcessPIDs()
}

func ProcessPIDs() ([]int, error) {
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
