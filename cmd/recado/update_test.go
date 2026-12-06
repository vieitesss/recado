package main

import (
	"errors"
	osexec "os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestUpdateInstallsOverTheRunningBinaryThenRunsSetup(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var ran []string
	var installDir string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if c.Args[0] == "sh" {
			installDir = lastEnv(c.Env, "RECADO_INSTALL_DIR")
		}
		return nil
	}
	out, err := exec(t, a, "", "upgrade")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c install-it", "/opt/bin/recado skill setup"}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
	if installDir != "/opt/bin" {
		t.Fatalf("RECADO_INSTALL_DIR = %q, want /opt/bin", installDir)
	}
	if !strings.Contains(out, "updated  /opt/bin/recado") {
		t.Fatalf("out = %q", out)
	}
}

func TestUpdateDefaultsToTheInstallScript(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var install string
	a.execCmd = func(c *osexec.Cmd) error {
		if c.Args[0] == "sh" {
			install = c.Args[2]
		}
		return nil
	}
	if _, err := exec(t, a, "", "update"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(install, installURL) || !strings.HasPrefix(install, "set -e;") {
		t.Fatalf("install = %q, want a set -e download of %s", install, installURL)
	}
}

func TestUpdateMainBuildsFromSource(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var ran []string
	var gobin string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if c.Args[0] == "sh" {
			gobin = lastEnv(c.Env, "GOBIN")
		}
		return nil
	}
	out, err := exec(t, a, "", "update", "--main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c " + mainInstallCmd, "/opt/bin/recado skill setup"}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
	if gobin != "/opt/bin" {
		t.Fatalf("GOBIN = %q, want /opt/bin", gobin)
	}
	if !strings.Contains(out, "updated  /opt/bin/recado") {
		t.Fatalf("out = %q", out)
	}
}

// A caller GOOS/GOARCH or GOFLAGS in the shell must not reach the build: a
// cross-compiled one cannot install into GOBIN, and -mod=vendor cannot query
// a module at all.
func TestUpdateMainBuildsForTheRunningPlatform(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("GOFLAGS", "-mod=vendor")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var env []string
	a.execCmd = func(c *osexec.Cmd) error {
		if c.Args[0] == "sh" {
			env = c.Env
		}
		return nil
	}
	if _, err := exec(t, a, "", "update", "--main"); err != nil {
		t.Fatal(err)
	}
	if got, want := lastEnv(env, "GOOS"), runtime.GOOS; got != want {
		t.Fatalf("GOOS = %q, want %q", got, want)
	}
	if got, want := lastEnv(env, "GOARCH"), runtime.GOARCH; got != want {
		t.Fatalf("GOARCH = %q, want %q", got, want)
	}
	// Not just unset: an empty GOFLAGS falls back to a "go env -w" value.
	if got, want := lastEnv(env, "GOFLAGS"), "-mod=mod"; got != want {
		t.Fatalf("GOFLAGS = %q, want %q", got, want)
	}
}

// go install into the install dir itself overwrites a running binary in place
// when the directory is not writable, and macOS then kills it. The build goes
// to a temp GOBIN in that directory and is moved over the binary.
func TestUpdateMainMovesTheBuildIntoPlace(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var install string
	a.execCmd = func(c *osexec.Cmd) error {
		if c.Args[0] == "sh" {
			install = c.Args[2]
		}
		return nil
	}
	if _, err := exec(t, a, "", "update", "--main"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(install, "set -e;") {
		t.Fatalf("install = %q, want it to run with set -e", install)
	}
	for _, want := range []string{
		`mktemp -d "$RECADO_INSTALL_DIR/.recado.XXXXXX"`,
		`trap 'rm -rf "$d"' EXIT`,
		`GOBIN="$d" go install github.com/vieitesss/recado/cmd/recado@main`,
		`mv -f "$d/recado" "$RECADO_INSTALL_DIR/recado"`,
	} {
		if !strings.Contains(install, want) {
			t.Fatalf("install = %q, want it to contain %q", install, want)
		}
	}
}

func TestUpdateMainStillHonoursInstallCmd(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var ran []string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		return nil
	}
	if _, err := exec(t, a, "", "update", "--main"); err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c install-it", "/opt/bin/recado skill setup"}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
}

func TestUpdateMainNeedsGo(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	t.Setenv("PATH", "")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	n := 0
	a.execCmd = func(*osexec.Cmd) error { n++; return nil }
	_, err := exec(t, a, "", "update", "--main")
	if err == nil || !strings.Contains(err.Error(), "Go") {
		t.Fatalf("err = %v, want a Go toolchain error", err)
	}
	if n != 0 {
		t.Fatalf("commands run = %d, want 0", n)
	}
}

func TestUpdateStopsWhenInstallFails(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "boom")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	n := 0
	a.execCmd = func(*osexec.Cmd) error { n++; return errors.New("exit 1") }
	if _, err := exec(t, a, "", "update"); err == nil || n != 1 {
		t.Fatalf("err = %v, commands run = %d", err, n)
	}
}

// lastEnv is the value os/exec would use for key: the last entry wins.
func lastEnv(env []string, key string) string {
	val := ""
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			val = v
		}
	}
	return val
}
