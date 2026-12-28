package launch

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/state"
)

// removeLocalTempDir deletes one Subagent's TMPDIR under ~/.cache/recado/tmp.
// It runs the same shell deletion script as a remote Machine and never fails
// the close.
func removeLocalTempDir(errOut io.Writer, name string) {
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		return
	}
	cmd := exec.Command("/bin/sh", "-c", shell.DeleteTempDirScript(), "recado-tmpdir", suffix)
	cmd.Env = append(os.Environ(), "HOME="+state.ResolveHome())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintf(errOut, "[subagent] warning: %s\n", msg)
	}
}
