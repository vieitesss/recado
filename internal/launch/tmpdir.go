package launch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/vieitesss/recado/internal/launch/state"
)

// removeLocalTempDir deletes one Subagent's TMPDIR under ~/.cache/recado/tmp.
// It refuses symlinks along the path and never fails the close.
func removeLocalTempDir(errOut io.Writer, name string) {
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		return
	}
	path := state.ResolveHome()
	for _, part := range []string{".cache", "recado", "tmp", suffix} {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			if !os.IsNotExist(err) {
				fmt.Fprintf(errOut, "[subagent] warning: could not inspect temp directory %s: %v\n", path, err)
			}
			return
		}
		if info.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(errOut, "[subagent] warning: refusing to delete temp directory %s: symlink\n", path)
			return
		}
		if part == suffix {
			if !info.IsDir() {
				fmt.Fprintf(errOut, "[subagent] warning: refusing to delete temp path %s: not a directory\n", path)
				return
			}
			if err := os.RemoveAll(path); err != nil {
				fmt.Fprintf(errOut, "[subagent] warning: could not delete temp directory %s: %v\n", path, err)
			}
			return
		}
		if !info.IsDir() {
			return
		}
	}
}
