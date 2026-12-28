// Package testenv keeps package tests away from the owner's real machine.
package testenv

import (
	"os"
	"path/filepath"
)

// GuardClipboard puts failing stand-ins for wl-copy and pbcopy first on PATH
// and points WAYLAND_DISPLAY at a compositor that does not exist. Even a
// broken clipboard path in the code under test therefore cannot reach the
// owner's real clipboard. Call it from TestMain and call the returned cleanup
// after m.Run.
func GuardClipboard() (func(), error) {
	dir, err := os.MkdirTemp("", "recado-clipboard-guard-")
	if err != nil {
		return nil, err
	}
	script := []byte("#!/bin/sh\necho 'recado tests: clipboard guard stand-in' >&2\nexit 1\n")
	for _, name := range []string{"wl-copy", "pbcopy"} {
		if err := os.WriteFile(filepath.Join(dir, name), script, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
	}
	oldPath := os.Getenv("PATH")
	newPath := dir
	if oldPath != "" {
		newPath += string(os.PathListSeparator) + oldPath
	}
	if err := os.Setenv("PATH", newPath); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	oldWayland, hadWayland := os.LookupEnv("WAYLAND_DISPLAY")
	if err := os.Setenv("WAYLAND_DISPLAY", "wayland-nowhere"); err != nil {
		_ = os.Setenv("PATH", oldPath)
		_ = os.RemoveAll(dir)
		return nil, err
	}
	cleanup := func() {
		_ = os.RemoveAll(dir)
		_ = os.Setenv("PATH", oldPath)
		if hadWayland {
			_ = os.Setenv("WAYLAND_DISPLAY", oldWayland)
		} else {
			_ = os.Unsetenv("WAYLAND_DISPLAY")
		}
	}
	return cleanup, nil
}
