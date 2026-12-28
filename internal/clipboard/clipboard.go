// Package clipboard copies a short address to the system clipboard.
package clipboard

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// System says how to reach the clipboard. Zero fields use this process's
// platform and environment.
type System struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	Out      io.Writer // the terminal, for OSC 52
}

func (s System) goos() string {
	if s.GOOS != "" {
		return s.GOOS
	}
	return runtime.GOOS
}

func (s System) getenv(name string) string {
	if s.Getenv != nil {
		return s.Getenv(name)
	}
	return os.Getenv(name)
}

func (s System) lookPath(name string) (string, error) {
	if s.LookPath != nil {
		return s.LookPath(name)
	}
	return exec.LookPath(name)
}

// Copy starts copying text to the system clipboard. It returns a wait function
// that reports a failure of a clipboard command after it started, or nil when
// there is nothing left to wait for. OSC 52 carries no acknowledgement, so
// once the escape sequence is written Copy reports no failure.
func (s System) Copy(text string) (wait func() error, err error) {
	if overSSH(s.getenv) {
		return nil, s.osc52(text)
	}
	name := nativeCommand(s.goos(), s.getenv)
	if name == "" {
		return nil, s.osc52(text)
	}
	path, err := s.lookPath(name)
	if err != nil {
		return nil, s.osc52(text)
	}
	return s.run(name, path, text)
}

func overSSH(getenv func(string) string) bool {
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if getenv(name) != "" {
			return true
		}
	}
	return false
}

func nativeCommand(goos string, getenv func(string) string) string {
	switch goos {
	case "darwin":
		return "pbcopy"
	case "linux":
		if getenv("WAYLAND_DISPLAY") != "" {
			return "wl-copy"
		}
	}
	return ""
}

func (s System) run(name, path, text string) (func() error, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		r.Close()
		w.Close()
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	w.Close()
	cmd := exec.Command(path)
	cmd.Stdin = r
	// The child serves the clipboard after this process exits, so it must not
	// hold the view's terminal or receive its signals.
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	r.Close()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return func() error {
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}, nil
}

func (s System) osc52(text string) error {
	if s.Out == nil {
		return errors.New("OSC 52: no terminal")
	}
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x1b\\"
	if _, err := io.WriteString(s.Out, seq); err != nil {
		return fmt.Errorf("OSC 52: %w", err)
	}
	return nil
}
