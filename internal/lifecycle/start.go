package lifecycle

import (
	"os"
	"os/exec"
	"syscall"
)

// StartDetached launches the current executable with args and env added to the
// inherited environment, in a session of its own, and lets it go.
func StartDetached(args []string, env ...string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
