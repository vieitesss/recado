//go:build !linux

package proc

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/vieitesss/recado/internal/lsof"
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

// parseLsofCWD matches lsof -Fpn output against dir.
func parseLsofCWD(raw, dir string) map[int]bool {
	inside := make(map[int]bool)
	curPID := 0
	for _, line := range strings.Split(raw, "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			pid, err := strconv.Atoi(line[1:])
			if err != nil || pid <= 0 {
				curPID = 0
				continue
			}
			curPID = pid
		case 'n':
			if curPID > 0 && lsof.InsideDir(line[1:], dir) {
				inside[curPID] = true
			}
		}
	}
	return inside
}
