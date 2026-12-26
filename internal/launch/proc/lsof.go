package proc

import (
	"strconv"
	"strings"

	"github.com/vieitesss/recado/internal/lsof"
)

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
