// Package clipboard copies a short address to the system clipboard.
package clipboard

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// Delivery says how a copy reaches the clipboard: through OSC 52 for the
// caller to write to its terminal, or through a native command already started
// whose exit Wait reports.
type Delivery struct {
	OSC52 bool
	Wait  func() error
}

// System says how to reach the clipboard. Zero fields use this process's
// platform and environment.
type System struct {
	GOOS     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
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

// Copy starts copying text to the system clipboard, or says the caller must
// send it through OSC 52. OSC 52 carries no acknowledgement.
func (s System) Copy(text string) (Delivery, error) {
	if overSSH(s.getenv) {
		return Delivery{OSC52: true}, nil
	}
	name := nativeCommand(s.goos(), s.getenv)
	if name == "" {
		return Delivery{OSC52: true}, nil
	}
	path, err := s.lookPath(name)
	if err != nil {
		return Delivery{OSC52: true}, nil
	}
	wait, err := s.run(name, path, text)
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{Wait: wait}, nil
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
