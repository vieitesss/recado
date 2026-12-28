package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/lsof"
)

// lsofBin ships with macOS.
const lsofBin = "/usr/sbin/lsof"

func ProcessUID(pid int) (int, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, false
	}
	return int(proc.Eproc.Ucred.Uid), true
}

func ProcessArgs(pid int) ([]string, bool) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, false
	}
	args, _, ok, _ := parseProcArgs(data)
	return args, ok
}

func ProcessEnv(pid int) ([]string, bool) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, false
	}
	_, env, ok, envOK := parseProcArgs(data)
	return env, ok && envOK
}

func ProcessPIDs() ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(procs))
	for _, proc := range procs {
		if pid := int(proc.Proc.P_pid); pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// sstop is SSTOP of <sys/proc.h>, which x/sys/unix does not have.
const sstop = 4

// threadsStopped reports whether process pid is stopped, as by SIGSTOP: macOS
// gives one state for the whole process.
func threadsStopped(pid int) (bool, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && proc.Proc.P_stat == sstop, nil
}

// HoldsLock reports whether process pid has lockPath open. macOS does not say
// which of a file's openers holds its flock, so the caller's other checks (the
// lock is held, the command is this instance's process, and only one process is
// all that) stand in for it.
func HoldsLock(pid int, lockPath string) bool {
	pids, err := lockOpeners(lockPath)
	return err == nil && slices.Contains(pids, pid)
}

// HoldsAnyLock reports whether process pid holds the flock on any of paths.
// Here having one open counts as holding it, which errs towards waiting.
func HoldsAnyLock(pid int, paths []string) (bool, error) {
	out, err := runLsof("-n", "-P", "-p", strconv.Itoa(pid), "-Fn")
	if err != nil {
		return false, fmt.Errorf("list the files of process %d: %w", pid, err)
	}
	type wantedLock struct {
		path string
		info os.FileInfo
	}
	var wanted []wantedLock
	for _, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		wanted = append(wanted, wantedLock{path: path, info: info})
	}
	// Each name is on its own line, after an n.
	for line := range strings.Lines(string(out)) {
		name, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "n")
		if !ok {
			continue
		}
		if slices.ContainsFunc(wanted, func(want wantedLock) bool {
			return lsof.SameFile(name, want.path, want.info)
		}) {
			return true, nil
		}
	}
	return false, nil
}

func runLsof(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, lsofBin, args...).Output()
}

// lockOpeners returns the processes that have lockPath open.
func lockOpeners(lockPath string) ([]int, error) {
	out, err := runLsof("-t", "--", lockPath)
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
