package remote

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/attachment"
	"github.com/vieitesss/recado/internal/caller"
	"github.com/vieitesss/recado/internal/launch/recado"
	"github.com/vieitesss/recado/internal/launch/rex"
	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/ssh"
	"github.com/vieitesss/recado/internal/launch/state"
	"github.com/vieitesss/recado/internal/launch/util"
)

const remoteHookFailMarker = "__SUBAGENT_HOOK_FAIL__"

type remoteTarget struct {
	Conn
	localCWD    string
	localMain   string
	sessionName string
	repoRel     string
	headCommit  string
	baseCommits []string

	remoteHome      string
	remoteRepo      string
	remoteWT        string
	branch          string
	filesDir        string
	createdBranch   bool
	createdWorktree bool
	createdFiles    bool
}

func (r *remoteTarget) ValidateLocal(_ []string) error {
	target, err := Connect(r.host)
	if err != nil {
		return err
	}
	r.Conn = target

	if r.localMain == "" {
		return fmt.Errorf("launch --host %s needs --cwd in a git repository: %s", r.host, r.localCWD)
	}
	headOut, err := gitOutput(r.localCWD, "rev-parse", "HEAD")
	if err != nil || headOut == "" {
		return fmt.Errorf("launch --host %s: %s has no commit to push", r.host, r.localCWD)
	}
	basesOut, err := gitOutput(r.localMain, "rev-list", "--max-parents=0", headOut)
	if err != nil {
		return fmt.Errorf("cannot determine base commit of %s", r.localMain)
	}
	bases := strings.Fields(basesOut)
	if len(bases) == 0 {
		return fmt.Errorf("cannot determine base commit of %s", r.localMain)
	}

	homePhys := util.PhysicalDir(state.ResolveHome())
	if r.localMain == homePhys {
		return fmt.Errorf("launch --host %s: repo is HOME (%s), cannot place it relative to ~", r.host, r.localMain)
	}
	rel, err := filepath.Rel(homePhys, r.localMain)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("launch --host %s: repo %s is not under %s; it cannot be placed relative to ~ on %s", r.host, r.localMain, homePhys, r.host)
	}

	r.headCommit = headOut
	r.baseCommits = bases
	r.repoRel = filepath.ToSlash(rel)
	return nil
}

func (r *remoteTarget) CheckCaller(_ context.Context, _ *rex.Client, self addr.Address, resolve caller.Resolver) (string, error) {
	switch {
	case self.IsLocal():
		up, err := resolve.Upstream(self)
		if err != nil {
			return "", fmt.Errorf("recado whoami --upstream cannot give the caller's return address: %s", err)
		}
		return up.String(), nil
	case self.Upstream:
		return self.String(), nil
	}
	return "", fmt.Errorf("recado whoami returned an unusable address: %s", self)
}

func (r *remoteTarget) Prepare(ctx context.Context, rexClient *rex.Client, name string, skills []string, attachments []attachment.Attachment) (Prepared, error) {
	r.branch = name

	homeOut, err := r.runScript(ctx, nil, nil, `printf '%s\n' "$HOME"`)
	if err != nil {
		return Prepared{}, fmt.Errorf("ssh %s failed while looking up HOME on %s", r.host, r.host)
	}
	remoteHome := strings.TrimSuffix(homeOut, "\n")
	if !strings.HasPrefix(remoteHome, "/") {
		return Prepared{}, fmt.Errorf("ssh %s returned an unusable HOME: %s", r.host, remoteHome)
	}
	r.remoteHome = remoteHome
	r.remoteRepo = path.Join(remoteHome, r.repoRel)
	r.remoteWT = path.Join(remoteHome, "personal", filepath.Base(r.localMain)+"-"+name)

	if err := r.prepareRepoAndWorktree(ctx, name); err != nil {
		return Prepared{}, err
	}
	placed, filesDir, err := r.copyAttachments(ctx, name, attachments)
	if err != nil {
		return Prepared{}, err
	}
	recadoAttachesReport, err := r.runMiseAndSetup(ctx)
	if err != nil {
		return Prepared{}, err
	}
	skillsText, err := r.resolveSkills(ctx, skills)
	if err != nil {
		return Prepared{}, err
	}
	label := r.sessionName
	if label == "" {
		label = "subagents"
	}
	session, err := rexClient.EnsureSession(ctx, r.host, label, r.remoteHome)
	if err != nil {
		return Prepared{}, err
	}
	return Prepared{
		CWD:                  r.remoteWT,
		Main:                 r.localMain,
		Skills:               skillsText,
		Session:              session,
		Attachments:          placed,
		AttachmentsDir:       filesDir,
		RecadoAttachesReport: recadoAttachesReport,
	}, nil
}

func (r *remoteTarget) prepareRepoAndWorktree(ctx context.Context, branch string) error {
	args := make([]string, 0, 3+len(r.baseCommits))
	args = append(args, r.remoteRepo, r.remoteWT, "refs/heads/"+branch)
	args = append(args, r.baseCommits...)

	const repoPathTest = `repo_path_state() { ` +
		`if [ ! -e "$1" ] && [ ! -L "$1" ]; then printf 'missing'; return; fi; ` +
		`[ -d "$1" ] || { printf 'other'; return; }; ` +
		`if [ -e "$1/.git" ] && git -C "$1" rev-parse --git-dir >/dev/null 2>&1; then printf 'repo'; return; fi; ` +
		`if [ "$(git -C "$1" rev-parse --is-bare-repository 2>/dev/null)" = "true" ] && [ "$(git -C "$1" rev-parse --absolute-git-dir 2>/dev/null)" = "$(cd "$1" && pwd -P)" ]; then printf 'repo'; return; fi; ` +
		`if [ -z "$(ls -A "$1")" ] || [ "$(ls -A "$1")" = ".git" ]; then printf 'missing'; return; fi; ` +
		`printf 'other'; ` +
		`}; `

	const inspectScript = `repo="$1"; wt="$2"; ref="$3"; shift 3; ` + repoPathTest +
		`if [ -e "$wt" ] || [ -L "$wt" ]; then printf 'wt-exists\n'; exit 0; fi; ` +
		`state=$(repo_path_state "$repo"); ` +
		`if [ "$state" = "missing" ]; then printf 'repo-missing\n'; exit 0; fi; ` +
		`if [ "$state" != "repo" ]; then printf 'repo-not-git\n'; exit 0; fi; ` +
		`ready=0; [ -n "$(git -C "$repo" for-each-ref --count=1)" ] || ready=1; for base in "$@"; do if git -C "$repo" cat-file -e "$base^{commit}" >/dev/null 2>&1; then ready=1; break; fi; done; ` +
		`if [ "$ready" -ne 1 ]; then printf 'repo-lacks-base\n'; exit 0; fi; ` +
		`if git -C "$repo" show-ref --verify --quiet "$ref"; then printf 'branch-exists\n'; exit 0; fi; ` +
		`printf 'repo-ready\n'`

	stateOut, err := r.runScript(ctx, nil, args, inspectScript)
	if err != nil {
		return fmt.Errorf("ssh %s failed while checking %s", r.host, r.remoteRepo)
	}
	switch strings.TrimSpace(stateOut) {
	case "wt-exists":
		return fmt.Errorf("remote worktree already exists on %s: %s; refusing to overwrite", r.host, r.remoteWT)
	case "repo-not-git":
		return fmt.Errorf("remote path on %s is not a git repo: %s; refusing to overwrite", r.host, r.remoteRepo)
	case "repo-lacks-base":
		return fmt.Errorf("remote repo on %s lacks base commit (looked for roots %s): %s; refusing to overwrite", r.host, strings.Join(r.baseCommits, " "), r.remoteRepo)
	case "branch-exists":
		return fmt.Errorf("remote branch already exists on %s: %s; refusing to overwrite", r.host, branch)
	case "repo-missing":
		const initScript = `repo="$1"; ` + repoPathTest +
			`mkdir -p "$(dirname "$repo")" || exit 1; ` +
			`if [ "$(repo_path_state "$repo")" = "other" ]; then printf 'not a git repo; refusing to overwrite\n' >&2; exit 1; fi; ` +
			`attempt=0; while :; do attempt=$((attempt + 1)); ` +
			`if out=$(git init -q "$repo" 2>&1); then exit 0; fi; ` +
			`if [ "$attempt" -ge 5 ]; then rmdir "$repo" 2>/dev/null || :; [ -z "$out" ] || printf '%s\n' "$out" >&2; exit 1; fi; sleep 1; done`
		if _, err := r.runScript(ctx, nil, []string{r.remoteRepo}, initScript); err != nil {
			return fmt.Errorf("cannot initialize remote repo on %s: %s: %w", r.host, r.remoteRepo, err)
		}
	case "repo-ready":
	default:
		return fmt.Errorf("ssh %s returned unexpected state %q for %s", r.host, strings.TrimSpace(stateOut), r.remoteRepo)
	}

	r.createdBranch = true
	if err := r.gitPush(ctx, branch); err != nil {
		return err
	}

	personalDir := path.Join(r.remoteHome, "personal")
	r.createdWorktree = true
	if _, err := r.runScript(ctx, nil, []string{personalDir, r.remoteRepo, r.remoteWT, branch},
		`mkdir -p "$1" && git -C "$2" worktree add "$3" "$4"`); err != nil {
		return fmt.Errorf("cannot create remote worktree %s on %s", r.remoteWT, r.host)
	}
	return nil
}

func (r *remoteTarget) gitPush(ctx context.Context, branch string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", r.localMain, "push", r.sshTarget+":"+r.repoRel, r.headCommit+":refs/heads/"+branch)
	cmd.Env = ssh.GitEnv()
	configureGroupCancel(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("git push to %s failed for %s: %s", r.host, r.remoteRepo, msg)
		}
		return fmt.Errorf("git push to %s failed for %s: %w", r.host, r.remoteRepo, err)
	}
	return nil
}

func (r *remoteTarget) runMiseAndSetup(ctx context.Context) (bool, error) {
	const probeMarker = "recado-attaches-report="
	out, err := r.runScript(ctx, nil, []string{r.remoteWT},
		`cd "$1" || exit 1; `+
			`if command -v mise >/dev/null 2>&1; then mise trust || exit $?; fi; `+
			`if recado outbox --attachments --help >/dev/null 2>&1; then printf '`+probeMarker+`1\n'; else printf '`+probeMarker+`0\n'; fi`)
	if err != nil {
		return false, fmt.Errorf("mise trust failed in %s on %s", r.remoteWT, r.host)
	}
	attachesReport := strings.HasSuffix(strings.TrimSpace(out), probeMarker+"1")

	const setupScript = `wt="$1"; repo="$2"; ` +
		`hook="$wt/.agents/worktree-setup"; ` +
		`if [ ! -f "$hook" ] || [ ! -x "$hook" ]; then ` +
		`hook="$repo/.agents/worktree-setup"; ` +
		`if [ ! -f "$hook" ] || [ ! -x "$hook" ]; then exit 0; fi; ` +
		`fi; ` +
		`cd "$wt" || exit 1; ` +
		`out_file=$(mktemp "${TMPDIR:-/tmp}/subagent-worktree-setup.XXXXXX") || exit 1; ` +
		`trap 'rm -f "$out_file"' EXIT; ` +
		`rc=0; "$hook" >"$out_file" 2>&1 || rc=$?; ` +
		`if [ "$rc" -eq 0 ]; then exit 0; fi; ` +
		`printf '%s\n%s\n%d\n' '` + remoteHookFailMarker + `' "$hook" "$rc"; cat "$out_file"`

	out, err = r.runScript(ctx, nil, []string{r.remoteWT, r.remoteRepo}, setupScript)
	if err != nil {
		return false, fmt.Errorf("worktree setup failed in %s on %s: %w", r.remoteWT, r.host, err)
	}
	prefix := remoteHookFailMarker + "\n"
	if strings.HasPrefix(out, prefix) {
		rest := strings.TrimPrefix(out, prefix)
		lines := strings.SplitN(rest, "\n", 3)
		hookPath, rcStr, hookOut := "", "", ""
		if len(lines) > 0 {
			hookPath = lines[0]
		}
		if len(lines) > 1 {
			rcStr = lines[1]
		}
		if len(lines) > 2 {
			hookOut = strings.TrimRight(lines[2], "\n")
		}
		code, _ := strconv.Atoi(rcStr)
		return false, fmt.Errorf("worktree setup failed (%s) in %s (exit %d):\n%s", hookPath, r.remoteWT, code, hookOut)
	}
	return attachesReport, nil
}

func (r *remoteTarget) resolveSkills(ctx context.Context, names []string) (string, error) {
	if len(names) == 0 {
		return "", nil
	}
	args := make([]string, 0, 5+len(names))
	args = append(args,
		path.Join(r.remoteWT, ".agents", "skills"),
		path.Join(r.remoteRepo, ".agents", "skills"),
		path.Join(r.remoteHome, ".agents", "skills"),
		path.Join(r.remoteHome, ".pi", "agent", "skills"),
		path.Join(r.remoteHome, ".gemini", "config", "skills"),
	)
	args = append(args, names...)

	const skillScript = `r1="$1"; r2="$2"; r3="$3"; r4="$4"; r5="$5"; shift 5; ` +
		`for name in "$@"; do found=""; ` +
		`for root in "$r1" "$r2" "$r3" "$r4" "$r5"; do cand="$root/$name/SKILL.md"; if [ -f "$cand" ]; then found="$cand"; break; fi; done; ` +
		`if [ -n "$found" ]; then printf 'ok\t%s\n' "$found"; else printf 'missing\t%s\n' "$name"; fi; ` +
		`done`

	out, err := r.runScript(ctx, nil, args, skillScript)
	if err != nil {
		return "", fmt.Errorf("cannot resolve skills on %s: %w", r.host, err)
	}
	var missing []string
	var buf strings.Builder
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, line := range lines {
		if i >= len(names) {
			break
		}
		kind, val, ok := strings.Cut(line, "\t")
		if !ok {
			return "", fmt.Errorf("unexpected skill lookup output on %s: %s", r.host, line)
		}
		if kind == "missing" {
			missing = append(missing, val)
			continue
		}
		fmt.Fprintf(&buf, "- %s: %s\n", names[i], val)
	}
	if len(lines) != len(names) {
		return "", fmt.Errorf("unexpected skill count on %s: got %d, want %d", r.host, len(lines), len(names))
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("skills not installed for %s: %s", r.remoteWT, strings.Join(missing, " "))
	}
	return buf.String(), nil
}

func (r *remoteTarget) RemoteReport(ctx context.Context, store *state.Store, reportName string) (string, error) {
	records, err := store.List()
	if err != nil {
		return "", err
	}
	reportDir := path.Join(r.remoteRepo, ".agents", "reports")
	args := make([]string, 0, 2+len(records))
	args = append(args, reportDir, reportName)
	for _, rec := range records {
		if rec.Host == r.host && rec.RemoteReport != "" {
			args = append(args, rec.RemoteReport)
		}
	}

	const reportScript = `dir="$1"; name="$2"; shift 2; ` +
		`mkdir -p "$dir" || exit 1; ` +
		`round=1; ` +
		`while :; do ` +
		`if [ "$round" -eq 1 ]; then cand="$dir/$name.md"; else cand="$dir/$name-r$round.md"; fi; ` +
		`taken=0; ` +
		`if [ -e "$cand" ]; then taken=1; else for u in "$@"; do if [ "$u" = "$cand" ]; then taken=1; break; fi; done; fi; ` +
		`if [ "$taken" -eq 0 ]; then printf '%s\n' "$cand"; exit 0; fi; ` +
		`round=$((round + 1)); ` +
		`done`

	out, err := r.runScript(ctx, nil, args, reportScript)
	if err != nil {
		return "", fmt.Errorf("cannot prepare remote report on %s: %w", r.host, err)
	}
	remoteReport := strings.TrimSuffix(out, "\n")
	if remoteReport == "" {
		return "", fmt.Errorf("cannot prepare remote report on %s: empty path", r.host)
	}
	return remoteReport, nil
}

func (r *remoteTarget) WritePrompt(ctx context.Context, _ string, promptText string) (string, func(), error) {
	payload := promptText + "\n"
	localCmd := exec.CommandContext(ctx, "cksum")
	localCmd.Stdin = strings.NewReader(payload)
	localOut, err := localCmd.Output()
	if err != nil {
		return "", nil, fmt.Errorf("cannot checksum prompt locally: %w", err)
	}
	wantFields := strings.Fields(string(localOut))
	if len(wantFields) < 2 {
		return "", nil, fmt.Errorf("unexpected local cksum output: %q", string(localOut))
	}

	out, err := r.runScript(ctx, nil, nil, `mktemp "${TMPDIR:-/tmp}/subagent-prompt.XXXXXX"`)
	if err != nil {
		return "", nil, fmt.Errorf("cannot create a prompt file on %s", r.host)
	}
	promptPath := strings.TrimSuffix(out, "\n")
	if promptPath == "" {
		return "", nil, fmt.Errorf("cannot create a prompt file on %s", r.host)
	}
	remove := func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = r.runScript(bgCtx, nil, []string{promptPath}, `rm -f "$1"`)
	}

	sumOut, err := r.runScript(ctx, strings.NewReader(payload), []string{promptPath}, `cat > "$1" && cksum < "$1"`)
	if err != nil {
		remove()
		return "", nil, fmt.Errorf("cannot copy the prompt to %s", r.host)
	}
	gotFields := strings.Fields(sumOut)
	if len(gotFields) < 2 || gotFields[0] != wantFields[0] || gotFields[1] != wantFields[1] {
		remove()
		return "", nil, fmt.Errorf("the prompt reached %s damaged; launch again", r.host)
	}
	return promptPath, remove, nil
}

func (r *remoteTarget) Shell() []string { return []string{"/bin/sh", "-c"} }

func (r *remoteTarget) PromptRead(ctx context.Context, promptPath string) bool {
	_, err := r.runScript(ctx, nil, []string{promptPath}, `[ ! -e "$1" ]`)
	return err == nil
}

func (r *remoteTarget) AfterBriefRead(_ context.Context, rec state.Record) error {
	callerAddr, err := addr.Parse(rec.Caller)
	if err == nil {
		err = recado.OpenReturnRoute(rec.Host, callerAddr)
	}
	if err != nil {
		return fmt.Errorf("relay return route failed: %s; remote window %s (%s) on %s is open", err, rec.Window, rec.Block, rec.Host)
	}
	return nil
}

func (r *remoteTarget) KeptPromptNote(promptPath string) string {
	kept := fmt.Sprintf("prompt file kept on %s at %s; kept remote worktree %s and branch %s", r.host, promptPath, r.remoteWT, r.branch)
	if r.filesDir != "" {
		kept += fmt.Sprintf(" and copied files %s", r.filesDir)
	}
	return kept
}

func (r *remoteTarget) Cleanup() error {
	if !r.createdWorktree && !r.createdBranch && !r.createdFiles {
		return nil
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var left []string
	if r.createdFiles {
		if err := r.DeleteAttachments(bgCtx, r.filesDir, r.branch); err != nil {
			left = append(left, fmt.Sprintf("copied files %s", r.filesDir))
		}
		r.createdFiles = false
	}
	if r.createdWorktree {
		if _, err := r.runScript(bgCtx, nil, []string{r.remoteRepo, r.remoteWT},
			`git -C "$1" worktree remove --force "$2" >/dev/null 2>&1 || { rm -rf "$2" && git -C "$1" worktree prune >/dev/null 2>&1; }`); err != nil {
			left = append(left, fmt.Sprintf("remote worktree %s", r.remoteWT))
		}
		r.createdWorktree = false
	}
	if r.createdBranch {
		if _, err := r.runScript(bgCtx, nil, []string{r.remoteRepo, r.branch},
			`git -C "$1" branch -D "$2" >/dev/null 2>&1 || ! git -C "$1" show-ref --verify --quiet "refs/heads/$2"`); err != nil {
			left = append(left, fmt.Sprintf("branch %s", r.branch))
		}
		r.createdBranch = false
	}
	if len(left) > 0 {
		return fmt.Errorf("cleanup failed on %s; %s may be left", r.host, strings.Join(left, " and "))
	}
	return nil
}

// runScript is the single boundary where values reach remote shells, always
// quoted via shell.Quote into positional parameters (`set -- ...`).
func (c Conn) runScript(ctx context.Context, stdin io.Reader, args []string, body string) (string, error) {
	return runRemoteScript(ctx, c.sshTarget, stdin, args, body)
}

// RunScript runs body on the Host with stdin and quoted args.
func (c Conn) RunScript(ctx context.Context, stdin io.Reader, args []string, body string) (string, error) {
	return c.runScript(ctx, stdin, args, body)
}

func buildRemoteScript(args []string, body string) string {
	var script strings.Builder
	script.WriteString(shell.PathPrefix)
	if len(args) > 0 {
		script.WriteString("set --")
		for _, arg := range args {
			script.WriteByte(' ')
			script.WriteString(shell.Quote(arg))
		}
		script.WriteString("; ")
	}
	script.WriteString(body)
	return script.String()
}

func runRemoteScript(ctx context.Context, sshTarget string, stdin io.Reader, args []string, body string) (string, error) {
	return runRemoteScriptText(ctx, sshTarget, stdin, buildRemoteScript(args, body))
}

func runRemoteScriptText(ctx context.Context, sshTarget string, stdin io.Reader, script string) (string, error) {
	cmd, err := ssh.Command(ctx, sshTarget, script)
	if err != nil {
		return "", err
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	configureGroupCancel(cmd)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return outBuf.String(), nil
}

func configureGroupCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func gitOutput(dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", fullArgs...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}
