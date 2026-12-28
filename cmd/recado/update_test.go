package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// versionProbeTimeout is shortened by tests; update.go uses the 5 second default.
var versionProbeTimeout = 5 * time.Second

// resolvedPath returns path with symlinks resolved, or path itself when it
// cannot be resolved.
func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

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
		if len(c.Args) > 1 && c.Args[1] == "--version" {
			fmt.Fprint(c.Stdout, "recado v1.0.0\n")
		}
		return nil
	}
	out, err := exec(t, a, "", "upgrade")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c install-it", "/opt/bin/recado skill setup", "/opt/bin/recado --version"}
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
		if len(c.Args) > 1 && c.Args[1] == "--version" {
			fmt.Fprint(c.Stdout, "recado v1.0.0\n")
		}
		return nil
	}
	out, err := exec(t, a, "", "update", "--main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c " + mainInstallCmd, "/opt/bin/recado skill setup", "/opt/bin/recado --version"}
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
	if got, want := lastEnv(env, "GOFLAGS"), "-mod=mod"; got != want {
		t.Fatalf("GOFLAGS = %q, want %q", got, want)
	}
}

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
		`mv -f "$d/recado" "$RECADO_INSTALL_DIR/${RECADO_INSTALL_NAME:-recado}"`,
	} {
		if !strings.Contains(install, want) {
			t.Fatalf("install = %q, want it to contain %q", install, want)
		}
	}
}

func TestUpdateMainSetsGonoproxyBesideTheOwnersPatterns(t *testing.T) {
	const mainModule = "github.com/vieitesss/recado"
	for _, tc := range []struct {
		name          string
		gonoproxy     string
		goprivate     string
		configSetting string
		wantGonoproxy string
		wantGoprivate string
	}{
		{"nothing set", "", "", "", mainModule, ""},
		{"GONOPROXY set", "corp.example.com", "", "", "corp.example.com," + mainModule, ""},
		{"GOPRIVATE set", "", "corp.example.com", "", "corp.example.com," + mainModule, "corp.example.com"},
		{"GONOPROXY set with go env -w", "", "", "GONOPROXY=corp.example.com", "corp.example.com," + mainModule, ""},
		{"GOPRIVATE set with go env -w", "", "", "GOPRIVATE=corp.example.com", "corp.example.com," + mainModule, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RECADO_INSTALL_CMD", "")
			t.Setenv("GONOPROXY", tc.gonoproxy)
			t.Setenv("GOPRIVATE", tc.goprivate)
			goenv := filepath.Join(t.TempDir(), "env")
			t.Setenv("GOENV", goenv)
			if tc.configSetting != "" {
				c := osexec.Command("go", "env", "-w", tc.configSetting)
				c.Env = append(os.Environ(), "GONOPROXY=", "GOPRIVATE=")
				if out, err := c.CombinedOutput(); err != nil {
					t.Fatalf("go env -w %s: %v: %s", tc.configSetting, err, out)
				}
			}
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
			if got := lastEnv(env, "GONOPROXY"); got != tc.wantGonoproxy {
				t.Fatalf("GONOPROXY = %q, want %q", got, tc.wantGonoproxy)
			}
			if got := lastEnv(env, "GOPRIVATE"); got != tc.wantGoprivate {
				t.Fatalf("GOPRIVATE = %q, want %q", got, tc.wantGoprivate)
			}
		})
	}
}

func TestUpdateWithoutMainLeavesGoProxyEnvironmentAlone(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	t.Setenv("GONOPROXY", "corp.example.com")
	t.Setenv("GOPRIVATE", "private.example.com")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var env []string
	a.execCmd = func(c *osexec.Cmd) error {
		if c.Args[0] == "sh" {
			env = c.Env
		}
		return nil
	}
	if _, err := exec(t, a, "", "update"); err != nil {
		t.Fatal(err)
	}
	if got := lastEnv(env, "GONOPROXY"); got != "corp.example.com" {
		t.Fatalf("GONOPROXY = %q, want the owner's pattern unchanged", got)
	}
	if got := lastEnv(env, "GOPRIVATE"); got != "private.example.com" {
		t.Fatalf("GOPRIVATE = %q, want the owner's pattern unchanged", got)
	}
}

func TestUpdateNamesTheInstalledVersion(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return "/opt/bin/recado", nil }
	var ran []string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if len(c.Args) > 1 && c.Args[1] == "--version" {
			fmt.Fprint(c.Stdout, "recado v1.2.3\n")
		}
		return nil
	}
	out, err := exec(t, a, "", "update")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sh -c install-it", "/opt/bin/recado skill setup", "/opt/bin/recado --version"}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
	if !strings.Contains(out, "updated  /opt/bin/recado (v1.2.3)") {
		t.Fatalf("out = %q, want the installed version beside the updated path", out)
	}
}

func TestUpdateReportsUpdatedWhenVersionFails(t *testing.T) {
	bin, out, _, err := runUpdateWithInstalledScript(t, "#!/bin/sh\necho 'recado v9.9.9'\necho 'unknown flag: --version' >&2\nexit 1\n")
	if err != nil {
		t.Fatalf("update: %v, want success: the version probe is optional", err)
	}
	if got, want := lastOutputLine(out), "updated  "+bin; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
	}
	if strings.Contains(out, "unknown flag") || strings.Contains(out, "v9.9.9") {
		t.Fatalf("out = %q, want neither the version's stderr nor its output on failure", out)
	}
}

func TestUpdateDoesNotWaitForHangingVersion(t *testing.T) {
	previous := versionProbeTimeout
	versionProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { versionProbeTimeout = previous })
	bin, out, elapsed, err := runUpdateWithInstalledScript(t, "#!/bin/sh\nexec sleep 3\n")
	if err != nil {
		t.Fatalf("update: %v, want success", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("update took %s, want the shortened version limit", elapsed)
	}
	if got, want := lastOutputLine(out), "updated  "+bin; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
	}
}

func TestUpdateDoesNotWaitForChildHoldingVersionOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "holder.pid")
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err != nil {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	script := fmt.Sprintf("#!/bin/sh\nsleep 3 &\necho $! > %s\necho 'recado v1.2.3'\nexit 0\n", shellQuote(pidFile))
	bin, out, elapsed, err := runUpdateWithInstalledScript(t, script)
	if err != nil {
		t.Fatalf("update: %v, want success", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("update took %s, want no wait for the child holding the output open", elapsed)
	}
	if got, want := lastOutputLine(out), "updated  "+bin+" (v1.2.3)"; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
	}
}

func TestUpdateUsesOnlyFirstVersionLineWithoutControlCharacters(t *testing.T) {
	bin, out, _, err := runUpdateWithInstalledScript(t, "#!/bin/sh\nprintf 'recado v1.2.3\\007\\r\\nextra line\\n'\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := lastOutputLine(out), "updated  "+bin+" (v1.2.3)"; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
	}
	if strings.Contains(out, "extra line") {
		t.Fatalf("out = %q, want only the first line of the version", out)
	}
}

func TestUpdateReportsUpdatedWhenVersionSaysNothing(t *testing.T) {
	bin, out, _, err := runUpdateWithInstalledScript(t, "#!/bin/sh\nexit 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := lastOutputLine(out), "updated  "+bin; got != want {
		t.Fatalf("last line = %q, want %q", got, want)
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
	want := []string{"sh -c install-it", "/opt/bin/recado skill setup", "/opt/bin/recado --version"}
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

func TestUpdateInstallsOverANonRecadoBinary(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	dir := resolvedPath(t.TempDir())
	bin := filepath.Join(dir, "recado-dev")
	if err := writeExecutable(bin, []byte("old-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return bin, nil }
	var ran []string
	var installName string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if c.Args[0] != "sh" {
			return nil
		}
		installName = lastEnv(c.Env, "RECADO_INSTALL_NAME")
		name := installName
		if name == "" {
			name = "recado"
		}
		target := filepath.Join(lastEnv(c.Env, "RECADO_INSTALL_DIR"), name)
		tmp := target + ".stub"
		if err := writeExecutable(tmp, []byte("new-binary"), 0o700); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}
	out, err := exec(t, a, "", "update")
	if err != nil {
		t.Fatal(err)
	}
	if installName != "recado-dev" {
		t.Errorf("RECADO_INSTALL_NAME = %q, want recado-dev", installName)
	}
	want := []string{"sh -c install-it", bin + " skill setup", bin + " --version"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if !strings.Contains(out, "updated  "+bin) {
		t.Errorf("out = %q, want it to report %s", out, bin)
	}
	if _, err := os.Stat(filepath.Join(dir, "recado")); !os.IsNotExist(err) {
		t.Errorf("a recado file appeared beside recado-dev: %v", err)
	}
	if got, err := os.ReadFile(bin); err != nil || string(got) != "new-binary" {
		t.Errorf("running binary = %q, %v; want new-binary", got, err)
	}
}

func TestUpdateSaysWhenTheInstallLeftTheBinaryUnchanged(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "old-install")
	dir := resolvedPath(t.TempDir())
	bin := filepath.Join(dir, "recado-dev")
	if err := writeExecutable(bin, []byte("old-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return bin, nil }
	var ran []string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if c.Args[0] != "sh" {
			return nil
		}
		// An install script older than RECADO_INSTALL_NAME writes recado.
		return writeExecutable(filepath.Join(lastEnv(c.Env, "RECADO_INSTALL_DIR"), "recado"), []byte("new-binary"), 0o700)
	}
	out, err := exec(t, a, "", "update")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "updated") {
		t.Errorf("out = %q, want no updated report when the running file did not change", out)
	}
	if !strings.Contains(out, "did not change") || !strings.Contains(out, bin) {
		t.Errorf("out = %q, want it to say %s did not change", out, bin)
	}
	want := []string{"sh -c old-install", bin + " skill setup"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if got, err := os.ReadFile(bin); err != nil || string(got) != "old-binary" {
		t.Errorf("running binary = %q, %v; want old-binary", got, err)
	}
}

func TestUpdateReportsInstalledWhenTheSameVersionReplacesTheFile(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "install-same-version")
	dir := resolvedPath(t.TempDir())
	bin := filepath.Join(dir, "recado")
	if err := writeExecutable(bin, []byte("same-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return bin, nil }
	a.execCmd = func(c *osexec.Cmd) error {
		if c.Args[0] != "sh" {
			return nil
		}
		name := lastEnv(c.Env, "RECADO_INSTALL_NAME")
		if name == "" {
			name = "recado"
		}
		target := filepath.Join(lastEnv(c.Env, "RECADO_INSTALL_DIR"), name)
		tmp := target + ".stub"
		if err := writeExecutable(tmp, []byte("same-binary"), 0o700); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}
	out, err := exec(t, a, "", "update")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "updated  "+bin) {
		t.Errorf("out = %q, want an updated report: reinstalling the same version is not a failure", out)
	}
}

func TestUpdateMainInstallsOverANonRecadoBinary(t *testing.T) {
	t.Setenv("RECADO_INSTALL_CMD", "")
	dir := resolvedPath(t.TempDir())
	bin := filepath.Join(dir, "recado-dev")
	if err := writeExecutable(bin, []byte("old-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return bin, nil }
	var ran []string
	var installName string
	a.execCmd = func(c *osexec.Cmd) error {
		ran = append(ran, strings.Join(c.Args, " "))
		if c.Args[0] != "sh" {
			return nil
		}
		installName = lastEnv(c.Env, "RECADO_INSTALL_NAME")
		name := installName
		if name == "" {
			name = "recado"
		}
		target := filepath.Join(lastEnv(c.Env, "RECADO_INSTALL_DIR"), name)
		tmp := target + ".stub"
		if err := writeExecutable(tmp, []byte("new-binary"), 0o700); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}
	out, err := exec(t, a, "", "update", "--main")
	if err != nil {
		t.Fatal(err)
	}
	if installName != "recado-dev" {
		t.Errorf("RECADO_INSTALL_NAME = %q, want recado-dev", installName)
	}
	want := []string{"sh -c " + mainInstallCmd, bin + " skill setup", bin + " --version"}
	if !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if !strings.Contains(out, "updated  "+bin) {
		t.Errorf("out = %q, want it to report %s", out, bin)
	}
	if _, err := os.Stat(filepath.Join(dir, "recado")); !os.IsNotExist(err) {
		t.Errorf("a recado file appeared beside recado-dev: %v", err)
	}
}

func TestInstallScriptInstallsUnderTheRequestedName(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("install.sh supports linux and darwin, not %s", runtime.GOOS)
	}
	archive := fmt.Sprintf("recado_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	fixture := t.TempDir()
	payload := []byte("#!/bin/sh\necho 'recado v9.9.9'\n")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "recado", Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, archive), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	if err := os.WriteFile(filepath.Join(fixture, "checksums.txt"), []byte(fmt.Sprintf("%x  %s\n", sum, archive)), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	curl := "#!/bin/sh\ncp \"$RECADO_TEST_DOWNLOAD_SOURCE/$(basename \"$2\")\" \"$4\"\n"
	if err := writeExecutable(filepath.Join(binDir, "curl"), []byte(curl), 0o700); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, installName string
	}{{"default name", ""}, {"requested name", "recado-dev"}, {"name with space", "recado dev"}, {"name with leading dash", "-recado"}} {
		t.Run(tc.name, func(t *testing.T) {
			installDir := t.TempDir()
			t.Setenv("RECADO_INSTALL_NAME", tc.installName)
			t.Setenv("RECADO_INSTALL_DIR", installDir)
			t.Setenv("RECADO_DOWNLOAD_URL", "https://downloads.invalid/releases")
			t.Setenv("RECADO_VERSION", "")
			t.Setenv("RECADO_UPDATING", "1")
			t.Setenv("HOME", t.TempDir())
			t.Setenv("RECADO_TEST_DOWNLOAD_SOURCE", fixture)
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			cmd := osexec.Command("sh", script)
			cmd.Env = os.Environ()
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("install.sh failed: %v: %s", err, out)
			}
			wantName := tc.installName
			if wantName == "" {
				wantName = "recado"
			}
			wantPath := filepath.Join(installDir, wantName)
			if got, err := os.ReadFile(wantPath); err != nil || !bytes.Equal(got, payload) {
				t.Errorf("installed file %s = %q, %v; want the release binary", wantPath, got, err)
			}
			other := "recado-dev"
			if wantName == "recado-dev" {
				other = "recado"
			}
			if _, err := os.Stat(filepath.Join(installDir, other)); !os.IsNotExist(err) {
				t.Errorf("install.sh also wrote %s: %v", other, err)
			}
			if !strings.Contains(string(out), "to "+wantPath) {
				t.Errorf("out = %q, want it to report %s", out, wantPath)
			}
		})
	}
}

func installScriptFixture(t *testing.T, payload []byte) string {
	t.Helper()
	archive := fmt.Sprintf("recado_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "recado", Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	fixture := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixture, archive), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	if err := os.WriteFile(filepath.Join(fixture, "checksums.txt"), []byte(fmt.Sprintf("%x  %s\n", sum, archive)), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func writeInstallCurl(t *testing.T, binDir string) {
	t.Helper()
	curl := "#!/bin/sh\ncp \"$RECADO_TEST_DOWNLOAD_SOURCE/$(basename \"$2\")\" \"$4\"\n"
	if err := writeExecutable(filepath.Join(binDir, "curl"), []byte(curl), 0o700); err != nil {
		t.Fatal(err)
	}
}

func runInstallScript(t *testing.T, fixture, binDir, installDir, name string) (string, error) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_INSTALL_NAME", name)
	t.Setenv("RECADO_INSTALL_DIR", installDir)
	t.Setenv("RECADO_DOWNLOAD_URL", "https://downloads.invalid/releases")
	t.Setenv("RECADO_VERSION", "")
	t.Setenv("RECADO_UPDATING", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RECADO_TEST_DOWNLOAD_SOURCE", fixture)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd := osexec.Command("sh", script)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func requireInstallOS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("install.sh supports linux and darwin, not %s", runtime.GOOS)
	}
}

func TestInstallScriptRefusesANameThatIsAPath(t *testing.T) {
	requireInstallOS(t)
	fixture := installScriptFixture(t, []byte("#!/bin/sh\necho 'recado v9.9.9'\n"))
	for _, name := range []string{".", "..", "sub/recado", "../recado", "/tmp/recado"} {
		t.Run(name, func(t *testing.T) {
			binDir := t.TempDir()
			marker := filepath.Join(t.TempDir(), "downloaded")
			curl := "#!/bin/sh\n: > \"$RECADO_TEST_CURL_CALLED\"\nexit 1\n"
			if err := writeExecutable(filepath.Join(binDir, "curl"), []byte(curl), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RECADO_TEST_CURL_CALLED", marker)
			installDir := t.TempDir()
			out, err := runInstallScript(t, fixture, binDir, installDir, name)
			if err == nil {
				t.Fatalf("install.sh accepted RECADO_INSTALL_NAME=%q: %s", name, out)
			}
			if !strings.Contains(out, "RECADO_INSTALL_NAME") {
				t.Errorf("out = %q, want a message about RECADO_INSTALL_NAME", out)
			}
			if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
				t.Errorf("install.sh downloaded before refusing the name: %v", statErr)
			}
			entries, readErr := os.ReadDir(installDir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Errorf("install.sh wrote %v before refusing the name", entries)
			}
		})
	}
}

func TestInstallScriptStagesInTheInstallDirWithoutTakingAnotherRunsFile(t *testing.T) {
	requireInstallOS(t)
	payload := []byte("#!/bin/sh\necho 'recado v9.9.9'\n")
	fixture := installScriptFixture(t, payload)
	binDir := t.TempDir()
	writeInstallCurl(t, binDir)
	logPath := filepath.Join(t.TempDir(), "mv.log")
	mv := "#!/bin/sh\nsource=\nfor arg in \"$@\"; do\n\tsource=$dest\n\tdest=$arg\ndone\nprintf '%s\\n' \"$source\" >> \"$RECADO_TEST_MV_LOG\"\nexec /bin/mv \"$@\"\n"
	if err := writeExecutable(filepath.Join(binDir, "mv"), []byte(mv), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECADO_TEST_MV_LOG", logPath)
	installDir := t.TempDir()
	other := filepath.Join(installDir, ".recado.new")
	if err := os.WriteFile(other, []byte("other run"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallScript(t, fixture, binDir, installDir, "")
	if err != nil {
		t.Fatalf("install.sh failed: %v: %s", err, out)
	}
	if got, err := os.ReadFile(other); err != nil || string(got) != "other run" {
		t.Errorf("another run's staged file = %q, %v; want it untouched", got, err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(log))
	if len(lines) == 0 {
		t.Fatal("install.sh did not rename the staged binary into place")
	}
	staged := lines[len(lines)-1]
	if filepath.Dir(staged) != installDir {
		t.Errorf("staged %s, want it in the install dir %s", staged, installDir)
	}
	if staged == other {
		t.Errorf("install.sh used another run's staged file %s", staged)
	}
	if got, err := os.ReadFile(filepath.Join(installDir, "recado")); err != nil || !bytes.Equal(got, payload) {
		t.Errorf("installed file = %q, %v; want the release binary", got, err)
	}
}

func TestInstallScriptRemovesTheStagedFileWhenInstallFails(t *testing.T) {
	requireInstallOS(t)
	fixture := installScriptFixture(t, []byte("#!/bin/sh\necho 'recado v9.9.9'\n"))
	binDir := t.TempDir()
	writeInstallCurl(t, binDir)
	if err := writeExecutable(filepath.Join(binDir, "mv"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	installDir := t.TempDir()
	out, err := runInstallScript(t, fixture, binDir, installDir, "")
	if err == nil {
		t.Fatalf("install.sh succeeded when the rename failed: %s", out)
	}
	entries, readErr := os.ReadDir(installDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Errorf("failed install left %v in %s", entries, installDir)
	}
}

func TestInstallScriptFailsWhenTheTargetIsADirectory(t *testing.T) {
	requireInstallOS(t)
	fixture := installScriptFixture(t, []byte("#!/bin/sh\necho 'recado v9.9.9'\n"))
	binDir := t.TempDir()
	writeInstallCurl(t, binDir)
	installDir := t.TempDir()
	target := filepath.Join(installDir, "recado")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallScript(t, fixture, binDir, installDir, "")
	if err == nil {
		t.Fatalf("install.sh succeeded when the target is a directory: %s", out)
	}
	if strings.Contains(out, "installed") {
		t.Errorf("out = %q, want no installed claim", out)
	}
	entries, readErr := os.ReadDir(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 1 || entries[0].Name() != "keep" {
		t.Errorf("target directory now holds %v, want only keep", entries)
	}
}

func TestInstallScriptCleansUpAndExitsOnSignals(t *testing.T) {
	requireInstallOS(t)
	script, err := filepath.Abs(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shells := []string{"sh"}
	if dash, err := osexec.LookPath("dash"); err == nil {
		shells = append(shells, dash)
	}
	for _, shell := range shells {
		for _, sig := range []struct {
			name string
			num  int
		}{{"INT", 2}, {"TERM", 15}, {"HUP", 1}} {
			t.Run(filepath.Base(shell)+"/"+sig.name, func(t *testing.T) {
				payload := []byte(fmt.Sprintf("#!/bin/sh\nkill -%s \"$PPID\"\nexit 0\n", sig.name))
				fixture := installScriptFixture(t, payload)
				binDir := t.TempDir()
				writeInstallCurl(t, binDir)
				installDir := t.TempDir()
				tmpRoot := t.TempDir()
				t.Setenv("RECADO_INSTALL_NAME", "")
				t.Setenv("RECADO_INSTALL_DIR", installDir)
				t.Setenv("RECADO_DOWNLOAD_URL", "https://downloads.invalid/releases")
				t.Setenv("RECADO_VERSION", "")
				t.Setenv("RECADO_UPDATING", "1")
				t.Setenv("HOME", t.TempDir())
				t.Setenv("RECADO_TEST_DOWNLOAD_SOURCE", fixture)
				t.Setenv("TMPDIR", tmpRoot)
				t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
				cmd := osexec.Command(shell, script)
				cmd.Env = os.Environ()
				out, err := cmd.CombinedOutput()
				exit, ok := err.(*osexec.ExitError)
				code := 0
				if exit != nil {
					code = exit.ExitCode()
				}
				if !ok || code != 128+sig.num {
					t.Fatalf("install.sh on SIG%s: err %v, exit %d; want %d: %s", sig.name, err, code, 128+sig.num, out)
				}
				if entries, readErr := os.ReadDir(installDir); readErr != nil || len(entries) != 0 {
					t.Errorf("install dir holds %v, %v; want no staged file", entries, readErr)
				}
				if entries, readErr := os.ReadDir(tmpRoot); readErr != nil || len(entries) != 0 {
					t.Errorf("temp dir holds %v, %v; want no temp dir", entries, readErr)
				}
			})
		}
	}
}

func TestInstallScriptFailsWhenTheInstalledBinaryDoesNotRun(t *testing.T) {
	requireInstallOS(t)
	fixture := installScriptFixture(t, []byte("#!/bin/sh\nexit 1\n"))
	binDir := t.TempDir()
	writeInstallCurl(t, binDir)
	installDir := t.TempDir()
	previous := []byte("#!/bin/sh\necho 'old recado'\n")
	target := filepath.Join(installDir, "recado")
	if err := os.WriteFile(target, previous, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallScript(t, fixture, binDir, installDir, "")
	if err == nil {
		t.Fatalf("install.sh succeeded when the installed binary failed: %s", out)
	}
	if strings.Contains(out, "installed") {
		t.Errorf("out = %q, want no installed claim", out)
	}
	if got, readErr := os.ReadFile(target); readErr != nil || !bytes.Equal(got, previous) {
		t.Errorf("previous binary = %q, %v; want it untouched byte for byte", got, readErr)
	}
}

func lastOutputLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

func runUpdateWithInstalledScript(t *testing.T, script string) (bin, out string, elapsed time.Duration, err error) {
	t.Helper()
	t.Setenv("RECADO_INSTALL_CMD", "install-it")
	dir := resolvedPath(t.TempDir())
	bin = filepath.Join(dir, "recado")
	if err := writeExecutable(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t, false)
	a.executable = func() (string, error) { return bin, nil }
	a.execCmd = func(c *osexec.Cmd) error {
		if len(c.Args) > 1 && c.Args[1] == "--version" {
			return c.Run()
		}
		if c.Args[0] == "sh" {
			tmp := bin + ".new"
			if err := writeExecutable(tmp, []byte(script), 0o700); err != nil {
				return err
			}
			return os.Rename(tmp, bin)
		}
		return nil
	}
	start := time.Now()
	out, err = exec(t, a, "", "update")
	return bin, out, time.Since(start), err
}

func lastEnv(env []string, key string) string {
	val := ""
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			val = v
		}
	}
	return val
}
