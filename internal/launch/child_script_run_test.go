package launch

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const childScriptAgent = `#!/bin/sh
out=${TEST_OUT:?}
printf '%s\n' "${1-}" > "$out/got-prompt"
printf '%s\n' "${KEEP_ME-}" > "$out/keep"
printf '%s\n' "${RECADO_ADDR-}" > "$out/addr"
printf '%s\n' "${TMPDIR-}" > "$out/tmpdir"
pwd > "$out/cwd"
`

const childScriptSystemdRun = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemd-run.log"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --) shift; break ;;
        -*) shift ;;
        *) break ;;
    esac
done
[ "$#" -gt 0 ] || exit 2
exec "$@"
`

const childScriptSystemdRunFail = `#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemd-run.log"
exit 1
`

type childScriptCase struct {
	root  string
	home  string
	bin   string
	agent string
}

func newChildScriptCase(t *testing.T, systemdRun, systemctl string) childScriptCase {
	t.Helper()
	root := t.TempDir()
	c := childScriptCase{
		root:  root,
		home:  filepath.Join(root, "home"),
		bin:   filepath.Join(root, "bin"),
		agent: filepath.Join(root, "agent"),
	}
	for _, dir := range []string{c.home, c.bin, filepath.Join(root, "logs")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	for _, tool := range []string{"cat", "rm", "mkdir"} {
		target, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("lookpath %s: %v", tool, err)
		}
		if err := os.Symlink(target, filepath.Join(c.bin, tool)); err != nil {
			t.Fatalf("symlink %s: %v", tool, err)
		}
	}
	if systemdRun != "" {
		writeChildScriptFile(t, filepath.Join(c.bin, "systemd-run"), systemdRun)
	}
	if systemctl != "" {
		writeChildScriptFile(t, filepath.Join(c.bin, "systemctl"), systemctl)
	}
	writeChildScriptFile(t, c.agent, childScriptAgent)
	return c
}

func writeChildScriptFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func (c childScriptCase) run(t *testing.T, name, outName string) (string, string, string, string, string) {
	t.Helper()
	out := filepath.Join(c.root, outName)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", out, err)
	}
	prompt := filepath.Join(c.root, name+fmt.Sprintf("-%s-prompt", outName))
	if err := os.WriteFile(prompt, []byte("brief\n"), 0o600); err != nil {
		t.Fatalf("write prompt: %v", err)
	}
	cmd := exec.Command("/bin/sh", "-c", childScript, name, prompt, "recado://local/manager", c.agent)
	cmd.Env = []string{
		"HOME=" + c.home,
		"PATH=" + c.bin,
		"FIXTURE_DIR=" + c.root,
		"TEST_OUT=" + out,
		"KEEP_ME=kept",
		"TMPDIR=" + filepath.Join(c.root, "host-tmp"),
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("childScript exit: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(prompt); !os.IsNotExist(err) {
		t.Fatalf("prompt file %s still exists (err=%v)", prompt, err)
	}
	read := func(file string) string {
		data, err := os.ReadFile(filepath.Join(out, file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		return strings.TrimRight(string(data), "\n")
	}
	return stderr.String(), read("got-prompt"), read("keep"), read("addr"), read("tmpdir")
}

func TestChildScriptRunsInSharedMemorySlice(t *testing.T) {
	systemctl := `#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemctl.log"
exit 0
`
	c := newChildScriptCase(t, childScriptSystemdRun, systemctl)
	runs := []struct {
		name string
		out  string
	}{
		{"subagent-build-abc123", "out-one"},
		{"subagent-adhoc-def456", "out-two"},
	}
	for _, run := range runs {
		stderr, prompt, keep, addr, tmpdir := c.run(t, run.name, run.out)
		if stderr != "" {
			t.Fatalf("%s: unexpected stderr:\n%s", run.name, stderr)
		}
		if prompt != "brief" || keep != "kept" || addr != run.name {
			t.Fatalf("%s: prompt=%q keep=%q addr=%q", run.name, prompt, keep, addr)
		}
		suffix := run.name[len(run.name)-6:]
		wantTmp := filepath.Join(c.home, ".cache", "recado", "tmp", suffix)
		if tmpdir != wantTmp {
			t.Fatalf("%s: TMPDIR = %q, want %q", run.name, tmpdir, wantTmp)
		}
		if info, err := os.Stat(wantTmp); err != nil || !info.IsDir() {
			t.Fatalf("%s: TMPDIR directory %s: info=%v err=%v", run.name, wantTmp, info, err)
		}
	}

	systemctlLog := readStringFile(t, filepath.Join(c.root, "systemctl.log"))
	lines := nonEmptyLines(systemctlLog)
	wantSet := "--user set-property --runtime recado-subagents.slice MemoryMax=60% MemorySwapMax=2G"
	if len(lines) != 2 {
		t.Fatalf("systemctl calls = %d, want 2:\n%s", len(lines), systemctlLog)
	}
	for _, line := range lines {
		if line != wantSet {
			t.Fatalf("systemctl call = %q, want %q", line, wantSet)
		}
	}

	runLog := readStringFile(t, filepath.Join(c.root, "systemd-run.log"))
	var scopes []string
	for _, line := range nonEmptyLines(runLog) {
		if strings.Contains(line, "--property=OOMPolicy=continue") && strings.Contains(line, c.agent) {
			scopes = append(scopes, line)
		}
	}
	if len(scopes) != 2 {
		t.Fatalf("systemd-run scopes = %d, want 2; log:\n%s", len(scopes), runLog)
	}
	for i, line := range scopes {
		suffix := runs[i].name[len(runs[i].name)-6:]
		for _, want := range []string{
			"--user",
			"--scope",
			"--quiet",
			"--slice=recado-subagents.slice",
			"--unit=recado-" + suffix,
			"--property=OOMPolicy=continue",
			c.agent,
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("scope line missing %q: %s", want, line)
			}
		}
	}
}

func TestChildScriptFallsBackWithoutWorkingSystemd(t *testing.T) {
	systemctlOK := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FIXTURE_DIR/systemctl.log\"\nexit 0\n"
	systemctlFail := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FIXTURE_DIR/systemctl.log\"\nexit 1\n"
	tests := []struct {
		name        string
		systemdRun  string
		systemctl   string
		wantRunCall bool
	}{
		{"systemd-run missing", "", systemctlOK, false},
		{"systemd-run fails", childScriptSystemdRunFail, systemctlOK, true},
		{"user manager fails", childScriptSystemdRun, systemctlFail, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newChildScriptCase(t, tc.systemdRun, tc.systemctl)
			const name = "subagent-build-fallback"
			stderr, prompt, keep, addr, tmpdir := c.run(t, name, "out")
			if prompt != "brief" || keep != "kept" || addr != name {
				t.Fatalf("fallback agent did not run as today: prompt=%q keep=%q addr=%q", prompt, keep, addr)
			}
			wantTmp := filepath.Join(c.home, ".cache", "recado", "tmp", name[len(name)-6:])
			if tmpdir != wantTmp {
				t.Fatalf("fallback TMPDIR = %q, want %q", tmpdir, wantTmp)
			}
			lines := nonEmptyLines(stderr)
			if len(lines) != 1 {
				t.Fatalf("stderr lines = %d, want exactly one warning:\n%s", len(lines), stderr)
			}
			if !strings.Contains(lines[0], "warning") || !strings.Contains(lines[0], "systemd") {
				t.Fatalf("warning = %q", lines[0])
			}
			if tc.wantRunCall {
				runLog := readStringFile(t, filepath.Join(c.root, "systemd-run.log"))
				if !strings.Contains(runLog, "--") {
					t.Fatalf("systemd-run was not called:\n%s", runLog)
				}
			}
		})
	}
}

func readStringFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
