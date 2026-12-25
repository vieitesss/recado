package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/launch/machines"
	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/ssh"
	"github.com/vieitesss/recado/internal/launch/state"
)

// Conn identifies one ssh Host and its resolved ssh target.
type Conn struct {
	host      string
	sshTarget string
}

// Connect validates host against machines.toml and resolves its ssh target.
func Connect(host string) (Conn, error) {
	target, err := sshTargetFor(host)
	if err != nil {
		return Conn{}, err
	}
	return Conn{host: host, sshTarget: target}, nil
}

// Target returns the resolved ssh target.
func (c Conn) Target() string { return c.sshTarget }

func sshTargetFor(host string) (string, error) {
	if _, err := exec.LookPath("ssh"); err != nil {
		return "", fmt.Errorf("ssh is not on PATH; %s needs ssh", host)
	}
	hosts, err := machines.Load()
	if err != nil {
		return "", err
	}
	h, ok := machines.Find(hosts, host)
	if !ok {
		return "", fmt.Errorf("unknown host: %s (not a recado ssh machine in machines.toml)", host)
	}
	if h.Kind != "ssh" {
		kind := h.Kind
		if kind == "" {
			kind = "unset"
		}
		return "", fmt.Errorf("host %s is not an ssh machine in recado machines.toml (kind: %s)", host, kind)
	}
	if h.Target == "" || strings.HasPrefix(h.Target, "-") {
		target := h.Target
		if target == "" {
			target = "<empty>"
		}
		return "", fmt.Errorf("host %s has an unusable ssh target: %s", host, target)
	}
	return h.Target, nil
}

// CopyReport copies a non-empty remote report to localPath through a temporary
// file and a rename. It reports false without error when the remote report is
// missing or empty.
func (c Conn) CopyReport(ctx context.Context, remotePath, localPath string) (bool, error) {
	if remotePath == "" || localPath == "" {
		return false, nil
	}
	report, err := c.runScript(ctx, nil, []string{remotePath}, `if [ ! -f "$1" ]; then exit 3; fi; cat "$1"`)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
			return false, nil
		}
		return false, fmt.Errorf("ssh %s failed while copying %s: %w", c.host, remotePath, err)
	}
	if report == "" {
		return false, nil
	}
	reportDir := filepath.Dir(localPath)
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return false, fmt.Errorf("cannot create report directory %s: %w", reportDir, err)
	}
	if err := state.WriteFileAtomic(localPath, []byte(report), 0o600); err != nil {
		return false, fmt.Errorf("cannot write report to %s: %w", localPath, err)
	}
	return true, nil
}

// Worktree is the remote worktree state read on a Host.
type Worktree struct {
	Status string
	Repo   string
	Tip    string
	Head   string
}

// WorktreeInfo reports whether wt is a git worktree, its main repo, the
// commit at branch and the worktree HEAD commit. Status is ok, wt-missing,
// not-git or no-branch. repoHint lets wt-missing still report the branch tip.
func (c Conn) WorktreeInfo(ctx context.Context, repoHint, wt, branch string) (Worktree, error) {
	out, err := c.runScript(ctx, nil, []string{repoHint, wt, branch}, `if [ ! -d "$2" ]; then
  tip=
  if [ -n "$1" ]; then tip=$(git -C "$1" rev-parse --verify "refs/heads/$3^{commit}" 2>/dev/null) || tip=; fi
  printf 'wt-missing\n%s\n%s\n\n' "$1" "$tip"
  exit 0
fi
common=$(git -C "$2" rev-parse --git-common-dir 2>/dev/null) || { printf 'not-git\n\n\n\n'; exit 0; }
case $common in /*) ;; *) common="$2/$common" ;; esac
repo=$(CDPATH='' cd "$common/.." 2>/dev/null && pwd -P) || { printf 'not-git\n\n\n\n'; exit 0; }
head=$(git -C "$2" rev-parse --verify "HEAD^{commit}" 2>/dev/null) || head=
tip=$(git -C "$2" rev-parse --verify "refs/heads/$3^{commit}" 2>/dev/null) || tip=
if [ -z "$tip" ]; then printf 'no-branch\n%s\n\n%s\n' "$repo" "$head"; exit 0; fi
printf 'ok\n%s\n%s\n%s\n' "$repo" "$tip" "$head"`)
	if err != nil {
		return Worktree{}, err
	}
	trimmed := strings.TrimSuffix(out, "\n")
	lines := strings.Split(trimmed, "\n")
	for len(lines) < 4 {
		lines = append(lines, "")
	}
	return Worktree{Status: lines[0], Repo: lines[1], Tip: lines[2], Head: lines[3]}, nil
}

// DirtyWorktree returns the porcelain status lines of a remote worktree.
func (c Conn) DirtyWorktree(ctx context.Context, wt string) ([]string, error) {
	out, err := c.runScript(ctx, nil, []string{wt}, `git -C "$1" status --porcelain --untracked-files=normal`)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// RemoveWorktree removes a remote worktree and deletes its branch only when
// branchTip is non-empty and the branch still points at that commit. When
// head is non-empty, removal refuses if the worktree HEAD moved from it.
func (c Conn) RemoveWorktree(ctx context.Context, repo, wt, branch, branchTip, head string) error {
	args := []string{repo, wt, branch, branchTip, head}
	checks := ""
	if head != "" {
		checks += `curHead=$(git -C "$2" rev-parse --verify "HEAD^{commit}" 2>/dev/null) || curHead=
if [ "$curHead" != "$5" ]; then
  printf 'remote worktree HEAD moved from %s to %s\n' "$5" "$curHead" >&2
  exit 1
fi
`
	}
	if branchTip != "" {
		checks += `cur=$(git -C "$1" rev-parse --verify "refs/heads/$3^{commit}" 2>/dev/null) || cur=
if [ -z "$cur" ] || [ "$cur" != "$4" ]; then
  printf 'remote branch %s no longer points at %s\n' "$3" "$4" >&2
  exit 1
fi
`
	}
	body := checks + `if [ -d "$2" ]; then
  git -C "$1" worktree remove --force "$2" || exit $?
else
  git -C "$1" worktree remove --force "$2" 2>/dev/null || true
fi`
	if branchTip != "" {
		body += `
cur=$(git -C "$1" rev-parse --verify "refs/heads/$3^{commit}" 2>/dev/null) || cur=
if [ -z "$cur" ] || [ "$cur" != "$4" ]; then
  printf 'remote branch %s no longer points at %s\n' "$3" "$4" >&2
  exit 1
fi
git -C "$1" branch -D "$3"`
	}
	_, err := c.runScript(ctx, nil, args, body)
	return err
}

// DiscardCommand returns the exact ssh command that discards uncommitted
// changes in wt.
func (c Conn) DiscardCommand(wt string) (string, error) {
	script := buildRemoteScript([]string{wt}, `git -C "$1" reset --hard HEAD && git -C "$1" clean -ffd`)
	return "ssh " + shell.Quote(c.sshTarget) + " " + shell.Quote(script), nil
}

const gateExitMarker = "__RECADO_GATE_EXIT__"

// GateResult is the outcome of a gate command run on a Host.
type GateResult struct {
	ExitCode    int
	Interrupted bool
}

// RunGate runs argv in dir on the Host with combined output written to out.
// On ctx cancellation it stops the gate and its children on the Host before
// returning Interrupted. A missing or unusable SSH session is an error, not a
// gate failure.
func (c Conn) RunGate(ctx context.Context, argv []string, dir string, out io.Writer) (GateResult, error) {
	if len(argv) == 0 {
		return GateResult{}, errors.New("gate command is empty")
	}
	token := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	args := make([]string, 0, 2+len(argv))
	args = append(args, dir, token)
	args = append(args, argv...)
	const body = `dir="$1"; token="$2"; shift 2
pidfile="${TMPDIR:-/tmp}/recado-check-$token.pid"
cd "$dir" || { printf 'cannot enter worktree %s on host\n' "$dir" >&2; exit 1; }
printf '%s\n' "$$" > "$pidfile" || { printf 'cannot record gate process in %s\n' "$pidfile" >&2; exit 1; }
rc=0
"$@" 2>&1 || rc=$?
rm -f "$pidfile"
printf '` + gateExitMarker + ` %s\n' "$rc" >&2
exit 0`
	script := buildRemoteScript(args, body)
	cmd, err := ssh.Command(context.WithoutCancel(ctx), c.sshTarget, script)
	if err != nil {
		return GateResult{}, fmt.Errorf("ssh %s failed while running the gate: %w", c.host, err)
	}
	cmd.Stdout = out
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return GateResult{}, fmt.Errorf("ssh %s failed while running the gate: %w", c.host, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		return c.parseGateResult(waitErr, errBuf.String())
	case <-ctx.Done():
		stopErr := c.stopGate(token)
		if stopErr != nil {
			_ = cmd.Process.Kill()
			select {
			case <-done:
			case <-time.After(time.Second):
			}
			return GateResult{}, fmt.Errorf("ssh %s failed while stopping the gate: %w", c.host, stopErr)
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			_ = cmd.Process.Kill()
			select {
			case <-done:
			case <-time.After(time.Second):
			}
			return GateResult{}, fmt.Errorf("ssh %s timed out waiting for the gate to stop", c.host)
		}
		return GateResult{Interrupted: true}, nil
	}
}

func (c Conn) parseGateResult(waitErr error, stderr string) (GateResult, error) {
	for _, line := range strings.Split(stderr, "\n") {
		if rest, ok := strings.CutPrefix(line, gateExitMarker+" "); ok {
			code, err := strconv.Atoi(strings.TrimSpace(rest))
			if err == nil && code >= 0 && code <= 255 {
				return GateResult{ExitCode: code}, nil
			}
		}
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" && waitErr != nil {
		msg = waitErr.Error()
	}
	if msg == "" {
		msg = "gate exit status was not reported"
	}
	return GateResult{}, fmt.Errorf("ssh %s failed while running the gate: %s", c.host, msg)
}

func (c Conn) stopGate(token string) error {
	const body = `pidfile="${TMPDIR:-/tmp}/recado-check-$1.pid"
i=0
while [ ! -s "$pidfile" ] && [ "$i" -lt 20 ]; do sleep 0.05; i=$((i + 1)); done
root=$(cat "$pidfile" 2>/dev/null) || root=
case $root in
  ''|*[!0-9]*) rm -f "$pidfile"; exit 0 ;;
esac
pids=$(ps -A -o pid= -o ppid= 2>/dev/null | awk -v root="$root" '
  { parent[$1] = $2; list[++n] = $1 }
  END {
    tree[root] = 1
    changed = 1
    while (changed) {
      changed = 0
      for (i = 1; i <= n; i++) {
        p = list[i]
        if (!(p in tree) && (parent[p] in tree)) { tree[p] = 1; changed = 1 }
      }
    }
    for (p in tree) printf "%s ", p
  }')
rm -f "$pidfile"
if [ -z "$pids" ]; then exit 0; fi
kill -TERM $pids 2>/dev/null || true
sleep 0.2
kill -KILL $pids 2>/dev/null || true
exit 0`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.runScript(ctx, nil, []string{token}, body)
	return err
}
