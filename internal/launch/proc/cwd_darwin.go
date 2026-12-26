//go:build !linux

package proc

import (
	"errors"
	"os"
	"os/exec"
)

func cwdPIDs(dir string, pids []int) (map[int]bool, error) {
	inside := make(map[int]bool)
	if len(pids) == 0 || dir == "" {
		return inside, nil
	}
	lsofBin, err := findLsof()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(lsofBin, "-a", "-d", "cwd", "-Fpn", "-p", joinPIDs(pids))
	out, err := cmd.Output()
	// lsof exits 1 when any requested pid has already exited or has no cwd match,
	// while still emitting matching records for the remaining pids on stdout.
	if err != nil && len(out) == 0 {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, err
		}
	}
	return parseLsofCWD(string(out), dir), nil
}

func findLsof() (string, error) {
	if p, err := exec.LookPath("lsof"); err == nil {
		return p, nil
	}
	if _, err := os.Stat("/usr/sbin/lsof"); err == nil {
		return "/usr/sbin/lsof", nil
	}
	return "", errors.New("lsof not found")
}
