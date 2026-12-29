package launch_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/testenv"
)

var (
	binaryPath                string
	templateRepoDir           string
	templateBinDir            string
	templatePlaceBinDir       string
	templatePlaceRemoteBinDir string
	templateSkillsDir         string
)

// gitMaintenanceOffEnv disables detached git auto maintenance so it cannot
// race template copies or t.TempDir cleanup. TestMain sets it in the process
// environment for direct git commands; buildEnv passes it to fixture commands.
var gitMaintenanceOffEnv = []string{
	"GIT_CONFIG_COUNT=2",
	"GIT_CONFIG_KEY_0=maintenance.auto",
	"GIT_CONFIG_VALUE_0=false",
	"GIT_CONFIG_KEY_1=gc.auto",
	"GIT_CONFIG_VALUE_1=0",
}

func TestMain(m *testing.M) {
	if os.Getenv("SUBAGENT_TEST_HOLD_LOCK") == "1" {
		os.Exit(m.Run())
	}
	// First, so the build and the git template below see the throwaway home too.
	cleanup, err := testenv.Guard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "launch test guard:", err)
		os.Exit(1)
	}
	for _, kv := range gitMaintenanceOffEnv {
		key, value, _ := strings.Cut(kv, "=")
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintf(os.Stderr, "set %s: %v\n", key, err)
			os.Exit(1)
		}
	}

	tmpDir, err := os.MkdirTemp("", "subagent-test-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp bin dir: %v\n", err)
		os.Exit(1)
	}
	bin := filepath.Join(tmpDir, "recado")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/recado")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build recado: %v\n%s\n", err, out)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	binaryPath = bin

	templateRepoDir = filepath.Join(tmpDir, "repo-template")
	if err := os.MkdirAll(templateRepoDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir template repo: %v\n", err)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	if out, err := exec.Command("git", "-C", templateRepoDir, "init", "-q").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "git init template: %v\n%s\n", err, out)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	if out, err := exec.Command(
		"git", "-C", templateRepoDir,
		"-c", "user.email=subagent@test",
		"-c", "user.name=subagent",
		"commit", "-q", "--allow-empty", "-m", "fixture",
	).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "git commit template: %v\n%s\n", err, out)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	_ = os.RemoveAll(filepath.Join(templateRepoDir, ".git", "hooks"))

	templateBinDir = filepath.Join(tmpDir, "bin-template")
	if err := os.MkdirAll(templateBinDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir template bin: %v\n", err)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	writeStubTemplates(templateBinDir)

	templatePlaceBinDir = filepath.Join(tmpDir, "place-bin-template")
	templatePlaceRemoteBinDir = filepath.Join(tmpDir, "place-remote-bin-template")
	for _, dir := range []string{templatePlaceBinDir, templatePlaceRemoteBinDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", dir, err)
			os.RemoveAll(tmpDir)
			os.Exit(1)
		}
	}
	writePlaceStubTemplates(templatePlaceBinDir, templatePlaceRemoteBinDir)

	templateSkillsDir = filepath.Join(tmpDir, "skills-template")
	writeSkillTemplates(templateSkillsDir)

	code := m.Run()
	os.RemoveAll(tmpDir)
	cleanup()
	os.Exit(code)
}

// testWaitTimeout is the single shared deadline for polling files, conditions,
// and child processes in tests. It is deliberately generous because it only
// costs wall time when a test actually fails.
const testWaitTimeout = 60 * time.Second

func waitForCondition(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWaitTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", testWaitTimeout, desc)
}

// newFIFOGate creates a FIFO kept open read-write by the test so a stub can
// block on a read and the test can release it later. Releasing first puts a
// regular file holding one empty line at the path, for a stub that has not
// opened it yet: a stub may say it is ready before it opens the gate. The
// open file description keeps the FIFO alive and feeds newlines to every
// reader that opened it before or while it was released, so none of them can
// block waiting for a writer that never comes.
func newFIFOGate(t *testing.T, path string) func() {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open fifo %s: %v", path, err)
	}
	var stopPipe [2]int
	if err := unix.Pipe(stopPipe[:]); err != nil {
		_ = unix.Close(fd)
		t.Fatalf("pipe for %s: %v", path, err)
	}
	unix.CloseOnExec(stopPipe[0])
	unix.CloseOnExec(stopPipe[1])

	released := make(chan struct{})
	stop := make(chan struct{})
	writerDone := make(chan struct{})
	var once sync.Once
	release := func() {
		once.Do(func() {
			// Renamed over the FIFO, so the path is never missing.
			next := path + ".released"
			if err := os.WriteFile(next, []byte("\n"), 0o600); err == nil {
				_ = os.Rename(next, path)
			}
			close(released)
		})
	}
	go func() {
		defer close(writerDone)
		<-released
		newlines := bytes.Repeat([]byte("\n"), 4096)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n, err := unix.Write(fd, newlines)
			if err == nil && n > 0 {
				continue
			}
			if err != nil && err != unix.EAGAIN && err != unix.EWOULDBLOCK && err != unix.EINTR {
				return
			}
			fds := []unix.PollFd{
				{Fd: int32(fd), Events: unix.POLLOUT},
				{Fd: int32(stopPipe[0]), Events: unix.POLLIN},
			}
			if _, err := unix.Poll(fds, -1); err != nil {
				if err == unix.EINTR {
					continue
				}
				return
			}
			if fds[1].Revents != 0 {
				return
			}
			if fds[0].Revents&unix.POLLOUT == 0 && fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
				return
			}
		}
	}()
	t.Cleanup(func() {
		release()
		close(stop)
		_, _ = unix.Write(stopPipe[1], []byte{0})
		<-writerDone
		_ = unix.Close(stopPipe[0])
		_ = unix.Close(stopPipe[1])
		_ = unix.Close(fd)
	})
	return release
}

// newFIFOHold creates a FIFO whose release closes the write end so a reader
// already blocked on it sees EOF, as when a test holds a child's stdin open
// and releases it. It is not a gate for readers racing open.
func newFIFOHold(t *testing.T, path string) func() {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open fifo %s: %v", path, err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = os.Remove(path)
			_, _ = f.Write([]byte("\n"))
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

type lineWatcher struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	want string
	once sync.Once
	seen chan struct{}
}

func newLineWatcher(want string) *lineWatcher {
	return &lineWatcher{want: want, seen: make(chan struct{})}
}

func (w *lineWatcher) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

func (w *lineWatcher) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func killRecordedPID(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || !pidAlive(pid) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	_ = waitPIDDead(t, pid)
}

type fixture struct {
	t             *testing.T
	root          string
	home          string
	stateDir      string
	tmpDir        string
	binDir        string
	repoDir       string
	env           map[string]string
	stageProfiles map[string]stageProfile
}

type modelProfile struct {
	Harness string
	Model   string
	Effort  string
}

func (p modelProfile) String() string {
	return p.Harness + "/" + p.Model + "/" + p.Effort
}

type stageProfile struct {
	modelProfile
	Fallback *modelProfile
}

func parseModelProfile(t *testing.T, s string) *modelProfile {
	t.Helper()
	if s == "-" {
		return nil
	}
	first := strings.IndexByte(s, '/')
	last := strings.LastIndexByte(s, '/')
	if first <= 0 || last <= first+1 || last >= len(s)-1 {
		t.Fatalf("cannot parse profile %q from stages output", s)
	}
	return &modelProfile{Harness: s[:first], Model: s[first+1 : last], Effort: s[last+1:]}
}

func (f *fixture) stageProfile(stage string) stageProfile {
	f.t.Helper()
	if f.stageProfiles == nil {
		f.stageProfiles = make(map[string]stageProfile)
	}
	if p, ok := f.stageProfiles[stage]; ok {
		return p
	}
	out, stderr, code := f.run("stages")
	if code != 0 {
		f.t.Fatalf("stages exit = %d, stderr:\n%s", code, stderr)
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		fields := strings.Fields(line)
		hi := -1
		for i, tok := range fields {
			if tok == "harness" {
				hi = i
				break
			}
		}
		if hi <= 0 || len(fields) < hi+8 {
			continue
		}
		if strings.Join(fields[:hi], " ") != stage {
			continue
		}
		if fields[hi+2] != "model" || fields[hi+4] != "effort" || fields[hi+6] != "fallback" {
			f.t.Fatalf("unexpected stages row format for %q: %s", stage, line)
		}
		p := stageProfile{
			modelProfile: modelProfile{Harness: fields[hi+1], Model: fields[hi+3], Effort: fields[hi+5]},
			Fallback:     parseModelProfile(f.t, fields[hi+7]),
		}
		f.stageProfiles[stage] = p
		return p
	}
	f.t.Fatalf("could not find stage %q in stages output:\n%s", stage, out)
	return stageProfile{}
}

// assertStageProfileLog checks that the harness ran with model and effort.
// Harnesses that ignore effort on the command line only check model.
func assertStageProfileLog(t *testing.T, f *fixture, p modelProfile, model, effort string) {
	t.Helper()
	log := f.readLog(p.Harness + ".log")
	assertContains(t, log, "--model="+model)
	switch p.Harness {
	case "pi":
		assertContains(t, log, "--thinking="+effort)
	case "claude":
		assertContains(t, log, "--effort="+effort)
	}
}

type stateRecord struct {
	Version      int       `json:"version"`
	Window       string    `json:"window"`
	Block        string    `json:"block"`
	Name         string    `json:"name"`
	Stage        string    `json:"stage"`
	Axis         string    `json:"axis,omitempty"`
	Item         string    `json:"item"`
	Caller       string    `json:"caller"`
	CWD          string    `json:"cwd"`
	Host         string    `json:"host"`
	Report       string    `json:"report"`
	RemoteReport string    `json:"remote_report,omitempty"`
	RemoteFiles  string    `json:"remote_files,omitempty"`
	Main         string    `json:"main,omitempty"`
	Base         string    `json:"base,omitempty"`
	LaunchTime   time.Time `json:"launch_time"`
	BriefRead    bool      `json:"brief_read"`
}

type stubWindow struct {
	Label    string `json:"label"`
	WindowID string `json:"window_id"`
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Parallel()

	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		root = rawRoot
	}
	failOnLeaks(t, rawRoot, root)
	home := filepath.Join(root, "home")
	stateDir := filepath.Join(root, "state")
	tmpDir := filepath.Join(root, "tmp")
	binDir := filepath.Join(root, "bin")
	repoDir := filepath.Join(root, "repo")

	for _, dir := range []string{home, stateDir, tmpDir, binDir, repoDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	initGitRepo(t, repoDir)
	installStubs(t, binDir)
	installStageSkills(t, home)

	return &fixture{
		t:        t,
		root:     root,
		home:     home,
		stateDir: stateDir,
		tmpDir:   tmpDir,
		binDir:   binDir,
		repoDir:  repoDir,
		env: map[string]string{
			"HOME":                         home,
			"XDG_STATE_HOME":               stateDir,
			"TMPDIR":                       tmpDir,
			"FIXTURE_DIR":                  root,
			"STUB_BIN":                     binDir,
			"SHELL":                        filepath.Join(binDir, "shell"),
			"REX_BLOCK":                    "block:test",
			"SUBAGENT_POLL_MS":             "2",
			"SUBAGENT_WAIT_POLL_MS":        "5",
			"SUBAGENT_STALL_CHECK_MS":      "10",
			"SUBAGENT_STARTUP_POLLS":       "0",
			"SUBAGENT_BRIEF_POLLS":         "10",
			"SUBAGENT_REGISTER_TIMEOUT_MS": "20",
			"RECADO_ADDR":                  "manager",
			"CLAUDECODE":                   "1",
			"PATH":                         binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		},
	}
}

func installStageSkills(t *testing.T, home string) {
	t.Helper()
	linkTree(t, templateSkillsDir, filepath.Join(home, ".agents", "skills"))
}

func writeSkillTemplates(skillsDir string) {
	skills := []string{
		"research", "why", "tdd", "coding", "principles",
		"writing-for-agents", "unslop", "zero-tech-debt",
		"retro", "review", "interrogate",
	}
	for _, skill := range skills {
		dir := filepath.Join(skillsDir, skill)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "mkdir skill %s: %v\n", skill, err)
			os.Exit(1)
		}
		content := fmt.Sprintf("---\nname: %s\n---\n", skill)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write skill %s: %v\n", skill, err)
			os.Exit(1)
		}
	}
}

func linkTree(t *testing.T, srcRoot, dstRoot string) {
	t.Helper()
	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if err := os.Link(path, dst); err == nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, info.Mode())
	})
	if err != nil {
		t.Fatalf("link tree %s -> %s: %v", srcRoot, dstRoot, err)
	}
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := copyTree(templateRepoDir, dir); err != nil {
		t.Fatalf("copy git repo template %s -> %s: %v", templateRepoDir, dir, err)
	}
}

func copyTree(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, info.Mode())
	})
}

func installStubs(t *testing.T, binDir string) {
	t.Helper()
	linkTree(t, templateBinDir, binDir)
}

func writeStubTemplates(binDir string) {

	rexStub := `#!/bin/sh
set -eu
server=local
while [ "$#" -gt 0 ]; do
    case "$1" in
        -S) server="$2"; shift 2 ;;
        --autostart=*) shift ;;
        *) break ;;
    esac
done
printf '%s %s\n' "$server" "$*" >> "$FIXTURE_DIR/rex.log"
if [ -f "$FIXTURE_DIR/rex-fail-$server" ]; then
    exit 1
fi
sub="${1:-}"
[ "$#" -gt 0 ] && shift
case "$sub" in
    whoami)
        if [ -f "$FIXTURE_DIR/rex-whoami-fail" ]; then
            printf 'Error: rex daemon unreachable\n' >&2
            exit 1
        fi
        if [ -f "$FIXTURE_DIR/rex-whoami.json" ]; then
            cat "$FIXTURE_DIR/rex-whoami.json"
        else
            printf '{"session_id":"session:test","block_id":"block:test"}\n'
        fi
        ;;
    ls)
        if [ -f "$FIXTURE_DIR/rex-ls-fail-$server" ]; then
            printf 'Error: no host named %s\n' "$server" >&2
            exit 1
        fi
        has_json=0
        for arg in "$@"; do
            if [ "$arg" = "--json" ]; then
                has_json=1
                break
            fi
        done
        if [ "$has_json" -eq 1 ]; then
            sessions_dir="$FIXTURE_DIR/rex-sessions-$server.d"
            created=0
            for f in "$sessions_dir"/s-*.json; do
                [ -f "$f" ] || continue
                created=1
                break
            done
            if [ "$created" -eq 0 ]; then
                if [ -f "$FIXTURE_DIR/rex-sessions-$server.json" ]; then
                    cat "$FIXTURE_DIR/rex-sessions-$server.json"
                else
                    printf '{"sessions":[]}\n'
                fi
                exit 0
            fi
            printf '{"sessions":['
            first=1
            if [ -f "$FIXTURE_DIR/rex-sessions-$server.json" ]; then
                raw=$(tr -d '\n' < "$FIXTURE_DIR/rex-sessions-$server.json")
                entries=$(printf '%s' "$raw" | sed 's/^.*"sessions":\[//; s/\]}$//')
                if [ -n "$entries" ] && [ "$entries" != "$raw" ]; then
                    printf '%s' "$entries"
                    first=0
                fi
            fi
            for f in "$sessions_dir"/s-*.json; do
                [ -f "$f" ] || continue
                if [ "$first" -eq 1 ]; then first=0; else printf ','; fi
                cat "$f"
            done
            printf ']}\n'
            exit 0
        fi
        if [ -f "$FIXTURE_DIR/rex-sessions-$server" ]; then
            cat "$FIXTURE_DIR/rex-sessions-$server"
        else
            printf 'main\n'
        fi
        ;;
    new)
        if [ -f "$FIXTURE_DIR/rex-new-fail-$server" ]; then
            printf 'Error: no host named %s\n' "$server" >&2
            exit 1
        fi
        if [ -f "$FIXTURE_DIR/rex-new-hold-$server" ]; then
            while [ -f "$FIXTURE_DIR/rex-new-hold-$server" ]; do sleep 0.01; done
        fi
        label=""
        while [ "$#" -gt 0 ]; do
            case "$1" in
                -c|--cwd) shift 2 ;;
                --*) shift ;;
                *) [ -n "$label" ] || label="$1"; shift ;;
            esac
        done
        [ -n "$label" ] || label="subagents"
        sessions_dir="$FIXTURE_DIR/rex-sessions-$server.d"
        mkdir -p "$sessions_dir"
        n=1
        while ! mkdir "$sessions_dir/s-$n" 2>/dev/null; do
            n=$((n + 1))
        done
        sid="session:remote-$label"
        if [ "$n" -gt 1 ]; then
            sid="$sid-$n"
        fi
        printf '{"label":"%s","session_id":"%s"}' "$label" "$sid" > "$sessions_dir/s-$n.json.tmp"
        mv "$sessions_dir/s-$n.json.tmp" "$sessions_dir/s-$n.json"
        printf '{"session_id":"%s"}\n' "$sid"
        ;;
    window)
        wsub="${1:-}"
        case "$wsub" in
            close)
                if [ -f "$FIXTURE_DIR/rex-close-fail-$server" ]; then
                    printf 'Error: window target "%s" not found\n' "${2:-}" >&2
                    exit 3
                fi
                if [ -f "$FIXTURE_DIR/rex-close-refusal-$server" ]; then
                    printf 'Error: Rex session not found; window still open\n' >&2
                    exit 1
                fi
                if [ -f "$FIXTURE_DIR/rex-close-notfound-$server" ]; then
                    printf 'Error: window target "%s" not found\n' "${2:-}" >&2
                    exit 1
                fi
                if [ -f "$FIXTURE_DIR/rex-close-error-$server" ]; then
                    printf 'Rex connection reset; window still open\n' >&2
                    exit 1
                fi
                exit 0
                ;;
            new)
                if [ -f "$FIXTURE_DIR/rex-window-new-fail" ]; then
                    cat "$FIXTURE_DIR/rex-window-new-fail" >&2
                    exit 1
                fi
                if [ -f "$FIXTURE_DIR/rex-window-new-bad" ]; then
                    cat "$FIXTURE_DIR/rex-window-new-bad"
                    exit 0
                fi
                shift
                label=""
                while [ "$#" -gt 0 ]; do
                    case "$1" in
                        -s) shift; label="${2:-}"; shift ;;
                        --) shift; break ;;
                        *) shift ;;
                    esac
                done
                [ "$#" -gt 0 ] || exit 1
                if [ ! -f "$FIXTURE_DIR/rex-skip-child" ]; then
                    "$@" >"$FIXTURE_DIR/rex-child-$$.log" 2>&1 || {
                        cat "$FIXTURE_DIR/rex-child-$$.log" >&2
                        exit 1
                    }
                fi
                n=1
                while ! mkdir "$FIXTURE_DIR/win-$n" 2>/dev/null; do
                    n=$((n + 1))
                done
                out="$FIXTURE_DIR/rex-window-$server-$n.json"
                printf '{"label":"%s","window_id":"win-%s"}' "$label" "$n" > "$out.tmp"
                mv "$out.tmp" "$out"
                printf '{"window_id":"win-%s","block_ids":["blk-%s"]}\n' "$n" "$n"
                ;;
            *)
                found=0
                for f in "$FIXTURE_DIR"/rex-window-"$server"-*.json; do
                    [ -f "$f" ] || continue
                    [ "$found" -eq 0 ] && printf '{"windows":[' || printf ','
                    found=1
                    cat "$f"
                done
                if [ "$found" -eq 1 ]; then
                    printf ']}\n'
                elif [ -f "$FIXTURE_DIR/rex-windows-$server.json" ]; then
                    cat "$FIXTURE_DIR/rex-windows-$server.json"
                else
                    printf '{"windows":[]}\n'
                fi
                ;;
        esac
        ;;
    block)
        block=""
        prev=""
        for arg in "$@"; do
            if [ "$prev" = "-b" ]; then
                block="$arg"
                break
            fi
            prev="$arg"
        done
        if [ -f "$FIXTURE_DIR/rex-block-fail-once" ]; then
            rm -f "$FIXTURE_DIR/rex-block-fail-once"
            printf 'Error: rex daemon unreachable\n' >&2
            exit 1
        fi
        if [ -n "$block" ] && [ -f "$FIXTURE_DIR/rex-block-err-$block" ]; then
            cat "$FIXTURE_DIR/rex-block-err-$block" >&2
            exit 3
        fi
        if [ -f "$FIXTURE_DIR/rex-alive-polls" ]; then
            max_polls=$(cat "$FIXTURE_DIR/rex-alive-polls")
            calls=1
            if [ -f "$FIXTURE_DIR/rex-calls" ]; then
                calls=$(($(cat "$FIXTURE_DIR/rex-calls") + 1))
            fi
            printf '%s\n' "$calls" > "$FIXTURE_DIR/rex-calls"
            if [ "$calls" -le "$max_polls" ]; then
                printf '{"last_exit":null}\n'
            else
                printf '{"last_exit":{"exit_code":0}}\n'
            fi
            exit 0
        fi
        if [ -n "$block" ] && [ -f "$FIXTURE_DIR/rex-process-$block.json" ]; then
            cat "$FIXTURE_DIR/rex-process-$block.json"
        elif [ -f "$FIXTURE_DIR/rex-process-$server.json" ]; then
            cat "$FIXTURE_DIR/rex-process-$server.json"
        else
            printf '{"last_exit":null}\n'
        fi
        ;;
    capture)
        if [ -f "$FIXTURE_DIR/rex-capture" ]; then
            cat "$FIXTURE_DIR/rex-capture"
        else
            printf 'simulated agent crash on startup\n'
        fi
        ;;
    *)
        exit 1
        ;;
esac
`
	shellStub := `#!/bin/sh
set -eu
case ":${PATH}:" in
    *":${STUB_BIN}:"*) ;;
    *) exit 99 ;;
esac
case "${1:-}" in
    -c|-lc) shift ;;
    *) exit 99 ;;
esac
exec /bin/sh -c "$@"
`
	recadoStub := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/recado.log"
exit 1
`
	piStub := `#!/bin/sh
set -eu
case ":${PATH}:" in
    *":${STUB_BIN}:"*) ;;
    *) exit 99 ;;
esac
while [ "$#" -gt 0 ]; do
    case "$1" in
        --model|--thinking|--append-system-prompt)
            printf '%s=%s\n' "$1" "$2" >> "$FIXTURE_DIR/pi.log"
            shift 2
            ;;
        --)
            shift
            [ "$#" -eq 1 ] || exit 1
            printf '%s\n' "$1" > "$FIXTURE_DIR/prompt.md"
            printf '%s\n' \
                "RECADO_ADDR=${RECADO_ADDR-<unset>}" \
                "RECADO_MANAGER=${RECADO_MANAGER-<unset>}" \
                "GIT_EDITOR=${GIT_EDITOR-<unset>}" \
                "GIT_SEQUENCE_EDITOR=${GIT_SEQUENCE_EDITOR-<unset>}" \
                "GIT_TERMINAL_PROMPT=${GIT_TERMINAL_PROMPT-<unset>}" \
                "GIT_PAGER=${GIT_PAGER-<unset>}" \
                "PAGER=${PAGER-<unset>}" \
                "GH_PROMPT_DISABLED=${GH_PROMPT_DISABLED-<unset>}" \
                "CLAUDECODE=${CLAUDECODE-<unset>}" \
                "ANTIGRAVITY_CONVERSATION_ID=${ANTIGRAVITY_CONVERSATION_ID-<unset>}" \
                "CODEX_THREAD_ID=${CODEX_THREAD_ID-<unset>}" \
                "CODEX_SESSION_ID=${CODEX_SESSION_ID-<unset>}" \
                >> "$FIXTURE_DIR/pi-env"
            exit 0
            ;;
        *) exit 1 ;;
    esac
done
exit 1
`
	agyStub := `#!/bin/sh
set -eu
case ":${PATH}:" in
    *":${STUB_BIN}:"*) ;;
    *) exit 99 ;;
esac
if [ "${1:-}" = "usage" ]; then
    if [ -f "$FIXTURE_DIR/agy-usage-fail" ]; then
        printf 'Error: cannot reach the quota service\n' >&2
        exit 1
    fi
    if [ -f "$FIXTURE_DIR/agy-usage" ]; then
        cat "$FIXTURE_DIR/agy-usage"
    else
        printf 'Gemini Models\tWeekly Limit Remaining\t100%%\t1970-01-01T00:00:00Z\n'
        printf 'Gemini Models\tFive Hour Limit Remaining\tdisabled\t\n'
        printf 'Claude and GPT models\tWeekly Limit Remaining\t100%%\t1970-01-01T00:00:00Z\n'
        printf 'Claude and GPT models\tFive Hour Limit Remaining\t100%%\t1970-01-01T00:00:00Z\n'
    fi
    exit 0
fi
prompt=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --model|--mode|--settings)
            printf '%s=%s\n' "$1" "$2" >> "$FIXTURE_DIR/agy.log"
            shift 2
            ;;
        -i)
            printf '%s\n' -i >> "$FIXTURE_DIR/agy.log"
            shift
            [ "$#" -eq 1 ] || exit 1
            prompt="$1"
            shift
            ;;
        *) exit 1 ;;
    esac
done
[ -n "$prompt" ] || exit 1
printf '%s\n' "$prompt" > "$FIXTURE_DIR/prompt.md"
printf '%s\n' \
    "RECADO_ADDR=${RECADO_ADDR-<unset>}" \
    "RECADO_MANAGER=${RECADO_MANAGER-<unset>}" \
    "GIT_EDITOR=${GIT_EDITOR-<unset>}" \
    "GIT_SEQUENCE_EDITOR=${GIT_SEQUENCE_EDITOR-<unset>}" \
    "GIT_TERMINAL_PROMPT=${GIT_TERMINAL_PROMPT-<unset>}" \
    "GIT_PAGER=${GIT_PAGER-<unset>}" \
    "PAGER=${PAGER-<unset>}" \
    "GH_PROMPT_DISABLED=${GH_PROMPT_DISABLED-<unset>}" \
    "CI=${CI-<unset>}" \
    "CLAUDECODE=${CLAUDECODE-<unset>}" \
    "CODEX_THREAD_ID=${CODEX_THREAD_ID-<unset>}" \
    "CODEX_SESSION_ID=${CODEX_SESSION_ID-<unset>}" \
    >> "$FIXTURE_DIR/agy-env"
`
	claudeStub := `#!/bin/sh
set -eu
case ":${PATH}:" in
    *":${STUB_BIN}:"*) ;;
    *) exit 99 ;;
esac
while [ "$#" -gt 0 ]; do
    case "$1" in
        --model|--effort|--permission-mode|--append-system-prompt)
            printf '%s=%s\n' "$1" "$2" >> "$FIXTURE_DIR/claude.log"
            shift 2
            ;;
        --)
            shift
            [ "$#" -eq 1 ] || exit 1
            printf '%s\n' "$1" > "$FIXTURE_DIR/prompt.md"
            printf '%s\n' \
                "RECADO_ADDR=${RECADO_ADDR-<unset>}" \
                "RECADO_MANAGER=${RECADO_MANAGER-<unset>}" \
                "GIT_EDITOR=${GIT_EDITOR-<unset>}" \
                "GIT_SEQUENCE_EDITOR=${GIT_SEQUENCE_EDITOR-<unset>}" \
                "GIT_TERMINAL_PROMPT=${GIT_TERMINAL_PROMPT-<unset>}" \
                "GIT_PAGER=${GIT_PAGER-<unset>}" \
                "PAGER=${PAGER-<unset>}" \
                "GH_PROMPT_DISABLED=${GH_PROMPT_DISABLED-<unset>}" \
                "CLAUDECODE=${CLAUDECODE-<unset>}" \
                "ANTIGRAVITY_CONVERSATION_ID=${ANTIGRAVITY_CONVERSATION_ID-<unset>}" \
                "CODEX_THREAD_ID=${CODEX_THREAD_ID-<unset>}" \
                "CODEX_SESSION_ID=${CODEX_SESSION_ID-<unset>}" \
                >> "$FIXTURE_DIR/claude-env"
            exit 0
            ;;
        *) exit 1 ;;
    esac
done
exit 1
`
	opencodeStub := `#!/bin/sh
set -eu
case ":${PATH}:" in
    *":${STUB_BIN}:"*) ;;
    *) exit 99 ;;
esac
[ "${1:-}" = "mini" ] || exit 1
printf 'subcmd=%s\n' "$1" >> "$FIXTURE_DIR/opencode.log"
shift
prompt=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --model)
            printf '%s=%s\n' "$1" "$2" >> "$FIXTURE_DIR/opencode.log"
            shift 2
            ;;
        --prompt)
            shift
            [ "$#" -eq 1 ] || exit 1
            prompt="$1"
            shift
            ;;
        *) exit 1 ;;
    esac
done
[ -n "$prompt" ] || exit 1
printf '%s\n' "$prompt" > "$FIXTURE_DIR/prompt.md"
printf '%s\n' \
    "RECADO_ADDR=${RECADO_ADDR-<unset>}" \
    "RECADO_MANAGER=${RECADO_MANAGER-<unset>}" \
    "GIT_EDITOR=${GIT_EDITOR-<unset>}" \
    "GIT_SEQUENCE_EDITOR=${GIT_SEQUENCE_EDITOR-<unset>}" \
    "GIT_TERMINAL_PROMPT=${GIT_TERMINAL_PROMPT-<unset>}" \
    "GIT_PAGER=${GIT_PAGER-<unset>}" \
    "PAGER=${PAGER-<unset>}" \
    "GH_PROMPT_DISABLED=${GH_PROMPT_DISABLED-<unset>}" \
    "CLAUDECODE=${CLAUDECODE-<unset>}" \
    "ANTIGRAVITY_CONVERSATION_ID=${ANTIGRAVITY_CONVERSATION_ID-<unset>}" \
    "CODEX_THREAD_ID=${CODEX_THREAD_ID-<unset>}" \
    "CODEX_SESSION_ID=${CODEX_SESSION_ID-<unset>}" \
    >> "$FIXTURE_DIR/opencode-env"
`
	sshStub := `#!/bin/sh
set -eu
unset GIT_PROTOCOL
has_n=0
target=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -n) has_n=1; shift ;;
        -o) shift 2 ;;
        -*) shift ;;
        *) target="$1"; shift; break ;;
    esac
done
if [ "$has_n" -eq 0 ] && [ "${1:-}" = "true" ]; then
    cat >/dev/null
fi
printf '%s %s\n' "$target" "$*" >> "$FIXTURE_DIR/ssh.log"
if [ -f "$FIXTURE_DIR/ssh-fail-$target" ]; then
    exit 1
fi
if [ "${1:-}" != "true" ] && { [ -n "${SSH_STUB_HOME:-}" ] || [ -n "${SSH_STUB_REMOTE_BIN:-}" ]; }; then
    if [ -n "${SSH_STUB_HOME:-}" ]; then
        mkdir -p "$SSH_STUB_HOME"
        HOME="$SSH_STUB_HOME"
        unset XDG_STATE_HOME RECADO_STATE_DIR
        export HOME
        if [ -n "${SSH_STUB_XDG_STATE_HOME:-}" ]; then
            XDG_STATE_HOME="$SSH_STUB_XDG_STATE_HOME"
            export XDG_STATE_HOME
        fi
        if [ -n "${SSH_STUB_RECADO_STATE_DIR:-}" ]; then
            RECADO_STATE_DIR="$SSH_STUB_RECADO_STATE_DIR"
            export RECADO_STATE_DIR
        fi
        cd "$SSH_STUB_HOME"
    fi
    if [ -n "${SSH_STUB_REMOTE_BIN:-}" ]; then
        PATH="$SSH_STUB_REMOTE_BIN:$PATH"
        export PATH
    fi
    exec /bin/sh -c "$*"
fi
exit 0
`
	writeTemplateExe(filepath.Join(binDir, "rex"), rexStub)
	writeTemplateExe(filepath.Join(binDir, "shell"), shellStub)
	writeTemplateExe(filepath.Join(binDir, "recado"), recadoStub)
	writeTemplateExe(filepath.Join(binDir, "pi"), piStub)
	writeTemplateExe(filepath.Join(binDir, "agy"), agyStub)
	writeTemplateExe(filepath.Join(binDir, "claude"), claudeStub)
	writeTemplateExe(filepath.Join(binDir, "opencode"), opencodeStub)
	writeTemplateExe(filepath.Join(binDir, "ssh"), sshStub)
	writeTemplateExe(filepath.Join(binDir, "systemd-run"), systemdRunStub)
	writeTemplateExe(filepath.Join(binDir, "systemctl"), systemctlStub)
}

const systemdRunStub = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemd-run.log"
if [ -f "$FIXTURE_DIR/systemd-run-fail" ]; then exit 1; fi
old=0
if [ -f "$FIXTURE_DIR/systemd-run-no-expand-option" ]; then old=1; fi
for arg in "$@"; do
    if [ "$arg" = "--help" ]; then
        printf '%s\n' "systemd-run [OPTIONS...] COMMAND [ARGS...]"
        if [ "$old" = 0 ]; then
            printf '%s\n' "     --expand-environment=BOOL    Control expansion of environment variables"
        fi
        exit 0
    fi
done
expand=1
if [ "$old" = 1 ]; then expand=0; fi
while [ "$#" -gt 0 ]; do
    case "$1" in
        --user|--scope|--quiet|--collect|--slice=*|--property=OOMPolicy=continue) shift ;;
        --property=TasksMax=*|--property=MemoryMax=*)
            if [ -f "$FIXTURE_DIR/systemd-run-no-limits" ]; then
                printf '%s\n' "Unknown assignment: ${1#--property=}" >&2
                exit 1
            fi
            shift ;;
        --expand-environment=no)
            if [ "$old" = 1 ]; then
                printf '%s\n' "systemd-run: unrecognized option '$1'" >&2
                exit 1
            fi
            expand=0
            shift ;;
        --) shift; break ;;
        *) printf '%s\n' "systemd-run: unrecognized option '$1'" >&2; exit 1 ;;
    esac
done
[ "$#" -gt 0 ] || exit 2
if [ "$expand" = 0 ]; then
    exec "$@"
fi
expand_arg() {
    _s=$1
    REPLY=
    while [ -n "$_s" ]; do
        case "$_s" in
            '$$'*)
                REPLY="${REPLY}\$"
                _s=${_s#'$$'}
                ;;
            '${'*'}'*)
                _rest=${_s#'${'}
                _name=${_rest%%'}'*}
                _tail=${_rest#*'}'}
                case "$_name" in
                    ''|[0-9]*|*[!A-Za-z0-9_]*)
                        REPLY="${REPLY}\${${_name}}"
                        ;;
                    *)
                        eval "_val=\${$_name-}"
                        REPLY="${REPLY}${_val}"
                        ;;
                esac
                _s=$_tail
                ;;
            *)
                _c=${_s%"${_s#?}"}
                REPLY="${REPLY}${_c}"
                _s=${_s#?}
                ;;
        esac
    done
}
quote_arg() {
    _s=$1
    _q="'"
    while [ -n "$_s" ]; do
        _c=${_s%"${_s#?}"}
        if [ "$_c" = "'" ]; then
            _q="${_q}'\\''"
        else
            _q="${_q}${_c}"
        fi
        _s=${_s#?}
    done
    QUOTED="${_q}'"
}
cmd=
n=$#
i=1
while [ "$i" -le "$n" ]; do
    eval "_arg=\${$i}"
    expand_arg "$_arg"
    quote_arg "$REPLY"
    cmd="$cmd $QUOTED"
    i=$((i + 1))
done
eval "set -- $cmd"
exec "$@"
`

const systemctlStub = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$FIXTURE_DIR/systemctl.log"
if [ -f "$FIXTURE_DIR/systemctl-fail" ]; then exit 1; fi
if [ "${2:-}" = show ]; then
    if [ -f "$FIXTURE_DIR/slice-show" ]; then
        cat "$FIXTURE_DIR/slice-show"
    else
        printf '%s\n' "MemoryCurrent=[not set]" "ControlGroup="
    fi
fi
exit 0
`

func writePlaceStubTemplates(binDir, remoteBinDir string) {
	writeTemplateExe(filepath.Join(binDir, "uname"), `#!/bin/sh
printf '%s\n' "${UNAME_STUB:-Darwin}"
`)
	writeTemplateExe(filepath.Join(binDir, "sysctl"), `#!/bin/sh
set -eu
[ "${1:-}" = -n ] || exit 1
case "${2:-}" in
    hw.ncpu) printf '%s\n' "${SYSCTL_NCPU:-8}" ;;
    vm.loadavg) printf '{ %s 1.00 1.00 }\n' "${SYSCTL_LOAD1:-0.40}" ;;
    hw.memsize) printf '%s\n' "${SYSCTL_MEMSIZE:-8589934592}" ;;
    *) exit 1 ;;
esac
`)
	writeTemplateExe(filepath.Join(binDir, "vm_stat"), `#!/bin/sh
set -eu
printf 'Mach Virtual Memory Statistics: (page size of %s bytes)\n' "${VM_STAT_PAGE_SIZE:-16384}"
printf 'Pages free:                               %s.\n' "${VM_STAT_FREE:-200000}"
printf 'Pages inactive:                           %s.\n' "${VM_STAT_INACTIVE:-200000}"
printf 'Pages speculative:                        %s.\n' "${VM_STAT_SPECULATIVE:-58752}"
printf 'Pages wired down:                         0.\n'
`)
	writeTemplateExe(filepath.Join(binDir, "ps"), `#!/bin/sh
set -eu
if [ "${1:-}" = -axo ]; then
    case "${2:-}" in
        *sess*) printf '%s\n' "${PS_STUB_TABLE_SESS:-}" ;;
        *) printf '%s\n' "${PS_STUB_TABLE:-}" ;;
    esac
    exit 0
fi
exec /bin/ps "$@"
`)
	writeTemplateExe(filepath.Join(remoteBinDir, "uname"), `#!/bin/sh
printf '%s\n' "${REMOTE_UNAME_STUB:-Linux}"
`)
	writeTemplateExe(filepath.Join(remoteBinDir, "nproc"), `#!/bin/sh
printf '%s\n' "${NPROC_STUB:-4}"
`)
}

func writeTemplateExe(path, content string) {
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "write stub %s: %v\n", path, err)
		os.Exit(1)
	}
}

func writeExe(t *testing.T, path, content string) {
	t.Helper()
	_ = os.Remove(path)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write stub %s: %v", path, err)
	}
}

func (f *fixture) setEnv(key, val string) {
	f.env[key] = val
}

func (f *fixture) unsetEnv(key string) {
	delete(f.env, key)
}

func (f *fixture) run(args ...string) (stdout, stderr string, exitCode int) {
	f.t.Helper()
	return f.runInDir(f.repoDir, "", args...)
}

func (f *fixture) runWithStdin(stdin string, args ...string) (stdout, stderr string, exitCode int) {
	f.t.Helper()
	return f.runInDir(f.repoDir, stdin, args...)
}

func (f *fixture) runInDir(dir, stdin string, args ...string) (stdout, stderr string, exitCode int) {
	f.t.Helper()
	cmd := exec.Command(binaryPath, append([]string{"subagent"}, args...)...)
	cmd.Dir = dir
	cmd.Env = f.buildEnv()
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode = 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			f.t.Fatalf("run %v: %v", args, err)
		}
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func (f *fixture) writeFixtureFile(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, name), []byte(content), 0o644); err != nil {
		f.t.Fatalf("write fixture file %s: %v", name, err)
	}
}

func (f *fixture) buildEnv() []string {
	env := make([]string, 0, len(f.env)+len(gitMaintenanceOffEnv))
	for k, v := range f.env {
		env = append(env, k+"="+v)
	}
	return append(env, gitMaintenanceOffEnv...)
}

func (f *fixture) windowsDir() string {
	xdg := f.env["XDG_STATE_HOME"]
	if filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "subagent", "windows")
	}
	return filepath.Join(f.home, ".local", "state", "subagent", "windows")
}

func (f *fixture) readRecords() map[string]stateRecord {
	f.t.Helper()
	entries, err := os.ReadDir(f.windowsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		f.t.Fatalf("readdir windows: %v", err)
	}
	byWindow := make(map[string]stateRecord, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.windowsDir(), entry.Name()))
		if err != nil {
			f.t.Fatalf("read state %s: %v", entry.Name(), err)
		}
		var rec stateRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			f.t.Fatalf("unmarshal state %s: %v", entry.Name(), err)
		}
		byWindow[rec.Window] = rec
	}
	return byWindow
}

func (f *fixture) onlyRecord() stateRecord {
	f.t.Helper()
	recs := f.readRecords()
	if len(recs) != 1 {
		f.t.Fatalf("expected 1 state record, got %d: %+v", len(recs), recs)
	}
	for _, rec := range recs {
		return rec
	}
	panic("unreachable")
}

func (f *fixture) seedRecord(fileName string, rec stateRecord) {
	f.t.Helper()
	if fileName == "" {
		sum := sha256.Sum256([]byte(rec.Window))
		fileName = hex.EncodeToString(sum[:]) + ".json"
	}
	if rec.Version == 0 {
		rec.Version = 1
	}
	if rec.Host == "" {
		rec.Host = "local"
	}
	if rec.LaunchTime.IsZero() {
		rec.LaunchTime = time.Now().UTC()
	}
	data, err := json.Marshal(rec)
	if err != nil {
		f.t.Fatalf("marshal record: %v", err)
	}
	f.seedRawStateFile(fileName, string(data)+"\n")
}

func (f *fixture) seedRawStateFile(fileName, content string) {
	f.t.Helper()
	dir := f.windowsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(content), 0o644); err != nil {
		f.t.Fatalf("write state file: %v", err)
	}
}

func (f *fixture) writeMachinesTOML(content string) {
	f.t.Helper()
	path := filepath.Join(f.home, ".config", "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatalf("mkdir recado config: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write machines.toml: %v", err)
	}
}

func (f *fixture) setRexWindows(server string, windows []stubWindow) {
	f.t.Helper()
	payload := struct {
		Windows []stubWindow `json:"windows"`
	}{Windows: windows}
	data, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatalf("marshal windows: %v", err)
	}
	path := filepath.Join(f.root, "rex-windows-"+server+".json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		f.t.Fatalf("write rex windows: %v", err)
	}
}

func (f *fixture) setRexProcessServer(server, jsonBody string) {
	f.t.Helper()
	path := filepath.Join(f.root, "rex-process-"+server+".json")
	if err := os.WriteFile(path, []byte(jsonBody), 0o644); err != nil {
		f.t.Fatalf("write rex process: %v", err)
	}
}

func (f *fixture) setRexProcessBlock(block, jsonBody string) {
	f.t.Helper()
	path := filepath.Join(f.root, "rex-process-"+block+".json")
	if err := os.WriteFile(path, []byte(jsonBody), 0o644); err != nil {
		f.t.Fatalf("write rex block process: %v", err)
	}
}

func (f *fixture) failRexServer(server string) {
	f.t.Helper()
	path := filepath.Join(f.root, "rex-fail-"+server)
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		f.t.Fatalf("write rex fail: %v", err)
	}
}

func (f *fixture) failSSHTarget(target string) {
	f.t.Helper()
	path := filepath.Join(f.root, "ssh-fail-"+target)
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		f.t.Fatalf("write ssh fail: %v", err)
	}
}

func (f *fixture) readLog(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, name))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		f.t.Fatalf("read log %s: %v", name, err)
	}
	return string(data)
}

func assertContains(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("expected output to contain %q, got:\n%s", want, got)
	}
}

func assertNotContains(t *testing.T, got, unwanted string) {
	t.Helper()
	if strings.Contains(got, unwanted) {
		t.Fatalf("expected output NOT to contain %q, got:\n%s", unwanted, got)
	}
}

type runResult struct {
	stdout string
	stderr string
	code   int
}

func (f *fixture) runAsync(args ...string) <-chan runResult {
	return f.runAsyncWith("", args...)
}

func (f *fixture) runWithStdinAsync(stdin string, args ...string) <-chan runResult {
	return f.runAsyncWith(stdin, args...)
}

func (f *fixture) runAsyncWith(stdin string, args ...string) <-chan runResult {
	done := make(chan runResult, 1)
	cmd := exec.Command(binaryPath, append([]string{"subagent"}, args...)...)
	cmd.Dir = f.repoDir
	cmd.Env = f.buildEnv()
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	p := startCmd(f.t, cmd)
	go func() {
		<-p.done
		code := 0
		if p.err != nil {
			if exitErr, ok := p.err.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		done <- runResult{outBuf.String(), errBuf.String(), code}
	}()
	return done
}

type runningCmd struct {
	t    *testing.T
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func startCmd(t *testing.T, cmd *exec.Cmd, releases ...func()) *runningCmd {
	t.Helper()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", cmd.Args, err)
	}
	pgid := cmd.Process.Pid
	p := &runningCmd{t: t, cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		// On macOS kill(-pgid, SIGKILL) returns EPERM when only zombies remain;
		// like ESRCH, the loop below still proves the group is gone.
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && err != syscall.ESRCH && err != syscall.EPERM {
			t.Errorf("kill process group %d for %v: %v", pgid, cmd.Args, err)
		}
		for _, release := range releases {
			release()
		}
		<-p.done
		deadline := time.Now().Add(testWaitTimeout)
		for {
			err := syscall.Kill(-pgid, 0)
			if err == syscall.ESRCH {
				return
			}
			if err != nil && err != syscall.EPERM {
				t.Errorf("check process group %d for %v: %v", pgid, cmd.Args, err)
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("process group %d for %v did not exit within %s", pgid, cmd.Args, testWaitTimeout)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	return p
}

func TestStartCmdCleanupEndsProcessGroupBeforeTempDirRemoval(t *testing.T) {
	var childPID int
	var dir string
	t.Run("fixture command with a background child", func(t *testing.T) {
		dir = t.TempDir()
		pidFile := filepath.Join(dir, "child.pid")
		cmd := exec.Command("/bin/sh", "-c", `sleep 300 & echo $! >"$1"; wait`, "_", pidFile)
		startCmd(t, cmd)
		childPID = waitForPIDFile(t, pidFile)
	})
	if childPID == 0 {
		t.Fatal("background child pid was not recorded")
	}
	t.Cleanup(func() {
		if pidAlive(childPID) {
			if err := syscall.Kill(childPID, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
				t.Errorf("kill leaked child %d: %v", childPID, err)
			}
		}
	})
	if pidAlive(childPID) {
		t.Fatalf("background child %d outlived the fixture command", childPID)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("fixture directory %s still exists: %v", dir, err)
	}
}

func (p *runningCmd) wait() error {
	p.t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(testWaitTimeout):
		p.t.Fatalf("%v did not exit within %s", p.cmd.Args, testWaitTimeout)
		return nil
	}
}

func (p *runningCmd) signal(sig os.Signal) error {
	p.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatalf("send %s: %v", sig, err)
	}
	return p.wait()
}

func holdLaunchLock(t *testing.T, stateDir string) func() {
	t.Helper()
	lockPath := filepath.Join(stateDir, "subagent", "launch.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("flock: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func gitOutput(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v\n%s", repo, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitOutputWithEnv(t *testing.T, repo string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v\n%s", repo, args, err, out)
	}
	return strings.TrimSpace(string(out))
}
