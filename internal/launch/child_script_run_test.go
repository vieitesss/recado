package launch_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/launch"
	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/state"
)

const childScriptAgent = `#!/bin/sh
out=${TEST_OUT:?}
printf '%s\n' "${1-}" > "$out/got-prompt"
printf '%s\n' "${KEEP_ME-}" > "$out/keep"
printf '%s\n' "${RECADO_ADDR-}" > "$out/addr"
printf '%s\n' "${TMPDIR-}" > "$out/tmpdir"
pwd > "$out/cwd"
`

const childScriptStartMarker = "__recado_child_script_start__"

// childScriptTimeoutStub stands in for the timeout tool, which macOS lacks.
// It kills the command with status 124 once the tenths-of-a-second limit passes.
const childScriptTimeoutStub = `#!/bin/sh
limit=$(( $1 * 10 ))
shift
"$@" &
pid=$!
elapsed=0
while kill -0 "$pid" 2>/dev/null; do
	if [ "$elapsed" -ge "$limit" ]; then
		if kill -TERM "$pid" 2>/dev/null; then
			wait "$pid" 2>/dev/null
			exit 124
		fi
	fi
	sleep 0.1
	elapsed=$((elapsed + 1))
done
wait "$pid"
`

type childScriptCase struct {
	root  string
	home  string
	bin   string
	agent string
}

type childScriptShell struct {
	name string
	path string
}

func childScriptShells(t *testing.T) []childScriptShell {
	t.Helper()
	shells := []childScriptShell{{name: "sh", path: "/bin/sh"}}
	for _, name := range []string{"bash", "zsh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		shells = append(shells, childScriptShell{name: name, path: path})
	}
	return shells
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
	for _, dir := range []string{c.home, c.bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// The login shell starts with a normal PATH so /etc/profile can run its
	// commands. The test HOME profiles run afterwards and point the script at
	// the stub bin alone; the warning stands in for profile output that must not
	// be mistaken for the script's own.
	profile := []byte("printf '%s\\n' 'profile noise' >&2\nPATH=" + shell.Quote(c.bin) + "\nexport PATH\n")
	for _, name := range []string{".profile", ".bash_profile", ".zprofile"} {
		if err := os.WriteFile(filepath.Join(c.home, name), profile, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	for _, tool := range []string{"cat", "rm", "mkdir", "sleep"} {
		target, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("lookpath %s: %v", tool, err)
		}
		if err := os.Symlink(target, filepath.Join(c.bin, tool)); err != nil {
			t.Fatalf("symlink %s: %v", tool, err)
		}
	}
	if systemdRun != "" {
		writeExe(t, filepath.Join(c.bin, "systemd-run"), systemdRun)
	}
	if systemctl != "" {
		writeExe(t, filepath.Join(c.bin, "systemctl"), systemctl)
	}
	writeExe(t, filepath.Join(c.bin, "timeout"), childScriptTimeoutStub)
	writeExe(t, c.agent, childScriptAgent)
	return c
}

func (c childScriptCase) run(t *testing.T, shellPath, name, outName, brief string) (string, string, string, string, string) {
	t.Helper()
	out := filepath.Join(c.root, outName)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", out, err)
	}
	prompt := filepath.Join(c.root, name+fmt.Sprintf("-%s-prompt", outName))
	if err := os.WriteFile(prompt, []byte(brief), 0o600); err != nil {
		t.Fatalf("write prompt: %v", err)
	}
	command := "printf '%s\\n' " + shell.Quote(childScriptStartMarker) + " >&2\n" + launch.ChildScript
	cmd := exec.Command(shellPath, "-lc", command, name, prompt, "recado://local/manager", c.agent)
	cmd.Env = []string{
		"HOME=" + c.home,
		"PATH=" + os.Getenv("PATH"),
		"FIXTURE_DIR=" + c.root,
		"TEST_OUT=" + out,
		"SUBAGENT_PLACE_ROOT=" + c.root,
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
	_, scriptStderr, ok := strings.Cut(stderr.String(), childScriptStartMarker+"\n")
	if !ok {
		t.Fatalf("child script did not start after the login profiles; stderr:\n%s", stderr.String())
	}
	read := func(file string) string {
		data, err := os.ReadFile(filepath.Join(out, file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		return strings.TrimRight(string(data), "\n")
	}
	return scriptStderr, read("got-prompt"), read("keep"), read("addr"), read("tmpdir")
}

func suffixOf(t *testing.T, name string) string {
	t.Helper()
	suffix, ok := state.SubagentSuffix(name)
	if !ok {
		t.Fatalf("name %q has no valid suffix", name)
	}
	return suffix
}

func TestChildScriptRunsInSharedMemorySlice(t *testing.T) {
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			c := newChildScriptCase(t, systemdRunStub, systemctlStub)
			runs := []struct {
				name string
				out  string
			}{
				{"subagent-build-abc123", "out-one"},
				{"subagent-adhoc-def456", "out-two"},
			}
			for _, run := range runs {
				stderr, prompt, keep, addr, tmpdir := c.run(t, sh.path, run.name, run.out, "brief\n")
				if stderr != "" {
					t.Fatalf("%s: unexpected stderr:\n%s", run.name, stderr)
				}
				if prompt != "brief" || keep != "kept" || addr != run.name {
					t.Fatalf("%s: prompt=%q keep=%q addr=%q", run.name, prompt, keep, addr)
				}
				wantTmp := filepath.Join(c.home, filepath.FromSlash(state.TempDirRel), suffixOf(t, run.name))
				if tmpdir != wantTmp {
					t.Fatalf("%s: TMPDIR = %q, want %q", run.name, tmpdir, wantTmp)
				}
				if info, err := os.Stat(wantTmp); err != nil || !info.IsDir() {
					t.Fatalf("%s: TMPDIR directory %s: info=%v err=%v", run.name, wantTmp, info, err)
				}
			}

			systemctlLog := readFileString(t, filepath.Join(c.root, "systemctl.log"))
			lines := setPropertyCalls(t, c)
			wantSet := "--user set-property --runtime recado-subagents.slice MemoryMax=60% MemorySwapMax=2G"
			if len(lines) != 2 {
				t.Fatalf("systemctl calls = %d, want 2:\n%s", len(lines), systemctlLog)
			}
			for _, line := range lines {
				if line != wantSet {
					t.Fatalf("systemctl call = %q, want %q", line, wantSet)
				}
			}

			runLog := readFileString(t, filepath.Join(c.root, "systemd-run.log"))
			var scopes []string
			for _, line := range nonEmptyLines(runLog) {
				if strings.Contains(line, "--property=OOMPolicy=continue") && strings.Contains(line, c.agent) {
					scopes = append(scopes, line)
				}
			}
			if len(scopes) != 2 {
				t.Fatalf("systemd-run scopes = %d, want 2; log:\n%s", len(scopes), runLog)
			}
			for _, line := range scopes {
				for _, want := range []string{
					"--user",
					"--scope",
					"--quiet",
					"--collect",
					"--slice=recado-subagents.slice",
					"--property=OOMPolicy=continue",
					c.agent,
				} {
					if !strings.Contains(line, want) {
						t.Fatalf("scope line missing %q: %s", want, line)
					}
				}
				if strings.Contains(line, "--unit") {
					t.Fatalf("scope names its unit: %s", line)
				}
			}
		})
	}
}

func TestChildScriptLimitsEachSubagent(t *testing.T) {
	const name = "subagent-build-lim001"
	tests := []struct {
		name    string
		meminfo string // empty: no /proc/meminfo to read
		want    string
	}{
		{"small Machine", "MemTotal:        4194304 kB\n", "3145728K"},
		{"medium Machine", "MemTotal:       28311552 kB\nMemFree:         1048576 kB\n", "7077888K"},
		{"large Machine", "MemFree:         1048576 kB\nMemTotal:       67108864 kB\n", "16777216K"},
		{"no meminfo", "", "3145728K"},
		{"no MemTotal", "MemFree:        67108864 kB\n", "3145728K"},
		{"MemTotal is not a number", "MemTotal:       unknown kB\n", "3145728K"},
		{"MemTotal is too long", "MemTotal:       18446744073709551615 kB\n", "3145728K"},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					c := newChildScriptCase(t, systemdRunStub, systemctlStub)
					if tc.meminfo != "" {
						if err := os.Mkdir(filepath.Join(c.root, "proc"), 0o755); err != nil {
							t.Fatalf("mkdir proc: %v", err)
						}
						writeAttachment(t, c.root, "proc/meminfo", tc.meminfo)
					}
					stderr, _, _, _, _ := c.run(t, sh.path, name, "out", "brief\n")
					if stderr != "" {
						t.Fatalf("unexpected stderr:\n%s", stderr)
					}
					scopes := scopeCalls(t, c)
					if len(scopes) != 2 || !strings.Contains(scopes[0], "-- /bin/sh -c true") || !strings.Contains(scopes[1], c.agent) {
						t.Fatalf("want one probe then the Subagent, got:\n%s", strings.Join(scopes, "\n"))
					}
					for _, line := range scopes {
						for _, want := range []string{"--property=TasksMax=1024 ", "--property=MemoryMax=" + tc.want + " ", "--property=OOMPolicy=continue "} {
							if !strings.Contains(line, want) {
								t.Fatalf("scope line missing %q: %s", want, line)
							}
						}
						if strings.Contains(line, "MemorySwapMax") {
							t.Fatalf("scope limits swap: %s", line)
						}
					}
				})
			}
		})
	}
}

// TestChildScriptLeavesRoomOnTheMachine checks the shared cap on a 64 GiB
// Machine: the ceiling is 40265318K, the reserve 10066329K and the floor what
// the Subagents use, without the file cache already on disk, plus 3145728K.
func TestChildScriptLeavesRoomOnTheMachine(t *testing.T) {
	const (
		name    = "subagent-build-cap001"
		cgroup  = "/user.slice/recado.slice/recado-subagents.slice"
		gib     = 1 << 30
		ceiling = "40265318K"
		unset   = "18446744073709551615" // older systemd prints an unset figure so
	)
	meminfo := func(availKB int) string {
		return fmt.Sprintf("MemTotal:       67108864 kB\nMemFree:         1048576 kB\nMemAvailable:   %d kB\n", availKB)
	}
	show := func(current int) string {
		return fmt.Sprintf("ControlGroup=%s\nMemoryCurrent=%d\n", cgroup, current)
	}
	unwritten := func(inactive, active, dirty, writeback int) string {
		return fmt.Sprintf("anon 4096\nfile 4096\ninactive_anon 8192\nactive_anon 8192\ninactive_file %d\nactive_file %d\nfile_dirty %d\nfile_writeback %d\n", inactive, active, dirty, writeback)
	}
	stat := func(inactive, active int) string { return unwritten(inactive, active, 0, 0) }
	const small = "MemTotal:        8388608 kB\nMemAvailable:    6291456 kB\n"
	tests := []struct {
		name    string
		meminfo string // empty: no /proc/meminfo to read
		show    string // empty: the slice does not exist yet
		stat    string // empty: no memory.stat to read
		want    string
	}{
		{"free Machine", meminfo(60000000), "", "", ceiling},
		{"busy Machine", meminfo(20000000), "", "", "9933671K"},
		{"first Launch on a full Machine", meminfo(10000000), "", "", "3145728K"},
		{"file cache is not counted twice", meminfo(20000000), show(8 * gib), stat(gib, gib), "16225127K"},
		{"running Subagents use more than the room", meminfo(2000000), show(30 * gib), stat(0, 0), "34603008K"},
		{"floor is above the ceiling", meminfo(2000000), show(40 * gib), stat(0, 0), "45088768K"},
		{"file cache does not raise the floor on an 8 GB Machine", small, show(4 * gib), stat(2*gib, gib+gib/2), "5033164K"},
		{"dirty file cache raises the floor", small, show(4 * gib), unwritten(2*gib, gib+gib/2, 2*gib+gib/2, 0), "6291456K"},
		{"file cache being written back raises the floor", small, show(4 * gib), unwritten(2*gib, gib+gib/2, 0, 2*gib+gib/2), "6291456K"},
		{"more dirty than file cache leaves all of MemoryCurrent in use", small, show(4 * gib), unwritten(2*gib, gib+gib/2, 4*gib, 0), "7340032K"},
		{"real use without file cache raises the cap", meminfo(2000000), show(30 * gib), stat(gib, gib), "32505856K"},
		{"file cache larger than MemoryCurrent counts as nothing in use", meminfo(20000000), show(gib), stat(gib, gib), "9933671K"},
		{"no meminfo", "", "", "", "60%"},
		{"no MemTotal", "MemAvailable:   20000000 kB\n", "", "", "60%"},
		{"no MemAvailable", "MemTotal:       67108864 kB\n", "", "", "60%"},
		{"MemAvailable is not a number", "MemTotal:       67108864 kB\nMemAvailable:   unknown kB\n", "", "", "60%"},
		{"slice says nothing", meminfo(20000000), "\n", "", "60%"},
		{"MemoryCurrent is not a number", meminfo(20000000), "ControlGroup=" + cgroup + "\nMemoryCurrent=unknown\n", stat(0, 0), "60%"},
		{"existing slice without MemoryCurrent", meminfo(20000000), "ControlGroup=" + cgroup + "\nMemoryCurrent=[not set]\n", stat(0, 0), "60%"},
		{"existing slice without a cgroup path", meminfo(20000000), "ControlGroup=\nMemoryCurrent=4096\n", stat(0, 0), "60%"},
		{"no memory.stat", meminfo(20000000), show(8 * gib), "", "60%"},
		{"no active_file", meminfo(20000000), show(8 * gib), "inactive_file 4096\nfile_dirty 0\nfile_writeback 0\n", "60%"},
		{"no file_dirty", meminfo(20000000), show(8 * gib), "inactive_file 4096\nactive_file 0\nfile_writeback 0\n", "60%"},
		{"no file_writeback", meminfo(20000000), show(8 * gib), "inactive_file 4096\nactive_file 0\nfile_dirty 0\n", "60%"},
		{"unset MemoryCurrent as a number, no cgroup", meminfo(20000000), "ControlGroup=\nMemoryCurrent=" + unset + "\n", "", "9933671K"},
		{"unset MemoryCurrent as a number, with a cgroup", meminfo(20000000), "ControlGroup=" + cgroup + "\nMemoryCurrent=" + unset + "\n", stat(0, 0), "60%"},
		{"MemTotal is too long", "MemTotal:       " + unset + " kB\nMemAvailable:   20000000 kB\n", "", "", "60%"},
		{"MemAvailable is too long", "MemTotal:       67108864 kB\nMemAvailable:   " + unset + " kB\n", "", "", "60%"},
		{"memory.stat value is too long", meminfo(20000000), show(8 * gib), "inactive_file " + unset + "\nactive_file 0\nfile_dirty 0\nfile_writeback 0\n", "60%"},
		{"4 TiB Machine", "MemTotal:       4294967296 kB\nMemAvailable:   1073741824 kB\n", show(2048 * gib), stat(0, 0), "2576980377K"},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					c := newChildScriptCase(t, systemdRunStub, systemctlStub)
					for _, file := range []struct{ path, data string }{
						{"proc/meminfo", tc.meminfo},
						{"slice-show", tc.show},
						{"sys/fs/cgroup" + cgroup + "/memory.stat", tc.stat},
					} {
						if file.data == "" {
							continue
						}
						if err := os.MkdirAll(filepath.Dir(filepath.Join(c.root, file.path)), 0o755); err != nil {
							t.Fatalf("mkdir for %s: %v", file.path, err)
						}
						writeAttachment(t, c.root, file.path, file.data)
					}
					stderr, _, _, _, _ := c.run(t, sh.path, name, "out", "brief\n")
					if stderr != "" {
						t.Fatalf("unexpected stderr:\n%s", stderr)
					}
					want := "--user set-property --runtime recado-subagents.slice MemoryMax=" + tc.want + " MemorySwapMax=2G"
					if got := setPropertyCalls(t, c); len(got) != 1 || got[0] != want {
						t.Fatalf("set-property calls = %q, want %q", got, want)
					}
				})
			}
		})
	}
}

// setPropertyCalls returns the systemctl calls that set the shared cap.
func setPropertyCalls(t *testing.T, c childScriptCase) []string {
	t.Helper()
	var calls []string
	for _, line := range nonEmptyLines(readFileString(t, filepath.Join(c.root, "systemctl.log"))) {
		if strings.Contains(line, "set-property") {
			calls = append(calls, line)
		}
	}
	return calls
}

// scopeCalls returns the systemd-run calls that asked for a scope.
func scopeCalls(t *testing.T, c childScriptCase) []string {
	t.Helper()
	var scopes []string
	for _, line := range nonEmptyLines(readFileString(t, filepath.Join(c.root, "systemd-run.log"))) {
		if strings.Contains(line, "--scope") {
			scopes = append(scopes, line)
		}
	}
	return scopes
}

func TestChildScriptKeepsSharedCapWhenLimitsAreRejected(t *testing.T) {
	const (
		name  = "subagent-build-rej001"
		brief = "line one: ${HOME} $HOME $$ `id`\nline two"
	)
	tests := []struct {
		name  string
		flags []string
	}{
		{"expanding systemd-run", nil},
		{"systemd without expand option", []string{"systemd-run-no-expand-option"}},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					c := newChildScriptCase(t, systemdRunStub, systemctlStub)
					for _, flag := range append(tc.flags, "systemd-run-no-limits") {
						writeAttachment(t, c.root, flag, "")
					}
					stderr, prompt, keep, addr, _ := c.run(t, sh.path, name, "out", brief)
					if prompt != brief || keep != "kept" || addr != name {
						t.Fatalf("prompt=%q keep=%q addr=%q", prompt, keep, addr)
					}
					lines := nonEmptyLines(stderr)
					if len(lines) != 1 || !strings.Contains(lines[0], "warning") || !strings.Contains(lines[0], "limits per Subagent are missing") {
						t.Fatalf("want one warning that the limits are missing, got:\n%s", stderr)
					}
					scopes := scopeCalls(t, c)
					last := scopes[len(scopes)-1]
					if !strings.Contains(last, c.agent) || !strings.Contains(last, "--slice=recado-subagents.slice") || !strings.Contains(last, "--property=OOMPolicy=continue") {
						t.Fatalf("Subagent did not start under the shared cap: %s", last)
					}
					if strings.Contains(last, "TasksMax") || strings.Contains(last, "MemoryMax") {
						t.Fatalf("Subagent started with rejected limits: %s", last)
					}
				})
			}
		})
	}
}

func TestChildScriptPreservesBrief(t *testing.T) {
	const (
		name  = "subagent-build-br0001"
		brief = "line one: ${HOME} $HOME $$ `id`\nline two"
	)
	tests := []struct {
		name  string
		flags []string
		old   bool
	}{
		{"expanding systemd-run", nil, false},
		{"systemd without expand option", []string{"systemd-run-no-expand-option"}, true},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					c := newChildScriptCase(t, systemdRunStub, systemctlStub)
					for _, flag := range tc.flags {
						writeAttachment(t, c.root, flag, "")
					}
					stderr, prompt, keep, addr, _ := c.run(t, sh.path, name, "out", brief)
					if stderr != "" {
						t.Fatalf("unexpected stderr:\n%s", stderr)
					}
					if prompt != brief {
						t.Fatalf("brief changed:\n got %q\nwant %q", prompt, brief)
					}
					if keep != "kept" || addr != name {
						t.Fatalf("keep=%q addr=%q", keep, addr)
					}
					runLog := readFileString(t, filepath.Join(c.root, "systemd-run.log"))
					scopeLine := ""
					for _, line := range nonEmptyLines(runLog) {
						if strings.Contains(line, "--property=OOMPolicy=continue") && strings.Contains(line, c.agent) {
							scopeLine = line
							break
						}
					}
					if scopeLine == "" {
						t.Fatalf("agent did not run in a capped scope; log:\n%s", runLog)
					}
					has := strings.Contains(scopeLine, "--expand-environment=no")
					if tc.old && has {
						t.Fatalf("passed --expand-environment=no to systemd-run without it: %s", scopeLine)
					}
					if !tc.old && !has {
						t.Fatalf("scope missing --expand-environment=no: %s", scopeLine)
					}
				})
			}
		})
	}
}

func TestChildScriptDoesNotNameScope(t *testing.T) {
	const name = "subagent-build-abc123"
	existingScope := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemd-run.log"
for arg in "$@"; do
    if [ "$arg" = "--unit=recado-abc123" ]; then
        printf '%s\n' "Failed to start transient scope unit: Unit recado-abc123.scope was already loaded or has a fragment file." >&2
        exit 1
    fi
done
while [ "$#" -gt 0 ]; do
    case "$1" in
        --user|--scope|--quiet|--collect|--slice=*|--property=OOMPolicy=continue|--property=TasksMax=*|--property=MemoryMax=*|--expand-environment=no) shift ;;
        --help) printf '%s\n' "--expand-environment=BOOL"; exit 0 ;;
        --) shift; break ;;
        *) printf '%s\n' "systemd-run: unrecognized option '$1'" >&2; exit 1 ;;
    esac
done
[ "$#" -gt 0 ] || exit 2
exec "$@"
`
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			c := newChildScriptCase(t, existingScope, systemctlStub)
			stderr, prompt, keep, addr, _ := c.run(t, sh.path, name, "out", "brief\n")
			if stderr != "" {
				t.Fatalf("unexpected stderr:\n%s", stderr)
			}
			if prompt != "brief" || keep != "kept" || addr != name {
				t.Fatalf("prompt=%q keep=%q addr=%q", prompt, keep, addr)
			}
			runLog := readFileString(t, filepath.Join(c.root, "systemd-run.log"))
			scopeLine := ""
			for _, line := range nonEmptyLines(runLog) {
				if strings.Contains(line, c.agent) {
					scopeLine = line
					break
				}
			}
			if scopeLine == "" {
				t.Fatalf("agent did not run in a scope; log:\n%s", runLog)
			}
			if strings.Contains(scopeLine, "--unit") {
				t.Fatalf("scope names its unit: %s", scopeLine)
			}
		})
	}
}

func TestChildScriptBoundsSlowUserManager(t *testing.T) {
	t.Parallel()
	const name = "subagent-build-slow01"
	tests := []struct {
		name       string
		systemdRun string
		systemctl  string
	}{
		{
			"set-property hangs",
			systemdRunStub,
			`#!/bin/sh
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemctl.log"
exec sleep 20
`,
		},
		{
			"probe hangs",
			`#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemd-run.log"
case "$*" in
    *"/bin/sh -c true"*) exec sleep 20 ;;
esac
while [ "$#" -gt 0 ]; do
    case "$1" in
        --) shift; break ;;
        -*) shift ;;
        *) break ;;
    esac
done
[ "$#" -gt 0 ] || exit 2
exec "$@"
`,
			systemctlStub,
		},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					c := newChildScriptCase(t, tc.systemdRun, tc.systemctl)
					start := time.Now()
					stderr, prompt, keep, addr, _ := c.run(t, sh.path, name, "out", "brief\n")
					elapsed := time.Since(start)
					if elapsed >= 17*time.Second {
						t.Fatalf("childScript took %s with a manager that never answers, want under 17s", elapsed)
					}
					if prompt != "brief" || keep != "kept" || addr != name {
						t.Fatalf("fallback agent did not run as today: prompt=%q keep=%q addr=%q", prompt, keep, addr)
					}
					lines := nonEmptyLines(stderr)
					if len(lines) != 1 {
						t.Fatalf("stderr lines = %d, want exactly one warning:\n%s", len(lines), stderr)
					}
					if !strings.Contains(lines[0], "warning") || !strings.Contains(lines[0], "systemd") {
						t.Fatalf("warning = %q", lines[0])
					}
				})
			}
		})
	}
}

func TestChildScriptFallsBackWithoutWorkingSystemd(t *testing.T) {
	tests := []struct {
		name        string
		systemdRun  string
		systemctl   string
		flags       []string
		noTimeout   bool
		wantRunCall bool
	}{
		{"systemd-run missing", "", systemctlStub, nil, false, false},
		{"systemd-run fails", systemdRunStub, systemctlStub, []string{"systemd-run-fail"}, false, true},
		{"user manager fails", systemdRunStub, systemctlStub, []string{"systemctl-fail"}, false, false},
		{"timeout missing", systemdRunStub, systemctlStub, nil, true, false},
	}
	for _, sh := range childScriptShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					c := newChildScriptCase(t, tc.systemdRun, tc.systemctl)
					for _, flag := range tc.flags {
						writeAttachment(t, c.root, flag, "")
					}
					if tc.noTimeout {
						if err := os.Remove(filepath.Join(c.bin, "timeout")); err != nil {
							t.Fatalf("remove timeout: %v", err)
						}
					}
					const name = "subagent-build-fallback"
					stderr, prompt, keep, addr, tmpdir := c.run(t, sh.path, name, "out", "brief\n")
					if prompt != "brief" || keep != "kept" || addr != name {
						t.Fatalf("fallback agent did not run as today: prompt=%q keep=%q addr=%q", prompt, keep, addr)
					}
					wantTmp := filepath.Join(c.home, filepath.FromSlash(state.TempDirRel), suffixOf(t, name))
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
					runLogPath := filepath.Join(c.root, "systemd-run.log")
					if tc.wantRunCall {
						runLog := readFileString(t, runLogPath)
						if !strings.Contains(runLog, "-- /bin/sh -c true") {
							t.Fatalf("systemd-run probe was not called:\n%s", runLog)
						}
					} else if data, err := os.ReadFile(runLogPath); err == nil && strings.TrimSpace(string(data)) != "" {
						t.Fatalf("systemd-run was called on fallback:\n%s", data)
					}
				})
			}
		})
	}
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
