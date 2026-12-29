package launch

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/attachment"
	"github.com/vieitesss/recado/internal/caller"
	agentharness "github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/launch/catalog"
	"github.com/vieitesss/recado/internal/launch/harness"
	"github.com/vieitesss/recado/internal/launch/placement"
	"github.com/vieitesss/recado/internal/launch/poll"
	"github.com/vieitesss/recado/internal/launch/recado"
	"github.com/vieitesss/recado/internal/launch/remote"
	"github.com/vieitesss/recado/internal/launch/rex"
	"github.com/vieitesss/recado/internal/launch/shell"
	"github.com/vieitesss/recado/internal/launch/state"
	"github.com/vieitesss/recado/internal/launch/util"
)

// tmpdirScript points TMPDIR at this Subagent's directory under ~/.cache/recado/tmp.
var tmpdirScript = `
subagent_suffix=${RECADO_ADDR#"${RECADO_ADDR%` + strings.Repeat("?", state.SuffixLen) + `}"}
subagent_tmpdir="$HOME/` + state.TempDirRel + `/$subagent_suffix"
if (umask 077 && mkdir -p "$subagent_tmpdir") 2>/dev/null; then
	export TMPDIR="$subagent_tmpdir"
else
	printf "%s\n" "[subagent] warning: cannot create TMPDIR $subagent_tmpdir; keeping inherited TMPDIR" >&2
fi
`

const (
	// subagentSlice is the shared capped slice every Subagent runs in.
	subagentSlice = "recado-subagents.slice"
	// subagentScopeArgs are spliced into the script so zsh never splits a variable.
	subagentScopeArgs = "--user --scope --quiet --collect --slice=" + subagentSlice + " --property=OOMPolicy=continue"
	// subagentTasksMax stops a runaway: systemd counts threads as tasks, and the highest measured peak was 184.
	subagentTasksMax = 1024
	// subagentRAMPercent is the share of the Machine's RAM one Subagent may use, so big builds grow with the Machine.
	subagentRAMPercent = 25
	// subagentMemoryMinKB is the budget Placement charges for a Subagent, so no limit is below it.
	subagentMemoryMinKB = placement.SubagentBudgetKB
	// sharedCapPercent is the most RAM all Subagents together get, so 40% stays for the owner and the system even on a free Machine.
	sharedCapPercent = 60
	// sharedReservePercent is what Placement keeps free on a Machine.
	sharedReservePercent = int(placement.MemoryReserveRatio * 100)
)

// limitsScript runs the Subagent in its own limited scope inside the shared capped slice, probing before exec because there is no way back.
var limitsScript = `
subagent_timeout=5
subagent_is_number() {
	case $1 in
	"" | *[!0-9]*) return 1 ;;
	esac
	# A longer figure would overflow the shells' 64-bit arithmetic; 16 digits can still be multiplied by 60.
	[ "${#1}" -le 16 ]
}
# The Machine may be remote, so both memory limits are worked out here, in KiB.
subagent_total_kb= subagent_available_kb=
if [ -r "${SUBAGENT_PLACE_ROOT:-}/proc/meminfo" ]; then
	while read -r subagent_key subagent_value subagent_unit; do
		case $subagent_key in
		MemTotal:) subagent_total_kb=$subagent_value ;;
		MemAvailable:) subagent_available_kb=$subagent_value ;;
		esac
	done <"${SUBAGENT_PLACE_ROOT:-}/proc/meminfo"
fi
subagent_memory_kb=0
subagent_is_number "$subagent_total_kb" && subagent_memory_kb=$((subagent_total_kb * ` + strconv.Itoa(subagentRAMPercent) + ` / 100))
[ "$subagent_memory_kb" -ge ` + strconv.Itoa(subagentMemoryMinKB) + ` ] || subagent_memory_kb=` + strconv.Itoa(subagentMemoryMinKB) + `
# The shared cap leaves room for the owner's programs, but is never below what the Subagents use plus one budget, or the kernel would kill them.
# Their use does not count file cache already written to disk: the kernel frees it before it kills, but not the rest.
subagent_shared_cap() {
	subagent_shared_max=` + strconv.Itoa(sharedCapPercent) + `%
	subagent_is_number "$subagent_total_kb" && subagent_is_number "$subagent_available_kb" || return 0
	subagent_current= subagent_cgroup=
	while IFS= read -r subagent_line; do
		case $subagent_line in
		# Older systemd prints an unset figure as the largest 64-bit number.
		MemoryCurrent=18446744073709551615) subagent_current="[not set]" ;;
		MemoryCurrent=*) subagent_current=${subagent_line#*=} ;;
		ControlGroup=*) subagent_cgroup=${subagent_line#*=} ;;
		esac
	done <<EOF
$(timeout "$subagent_timeout" systemctl --user show ` + subagentSlice + ` --property=MemoryCurrent --property=ControlGroup 2>/dev/null)
EOF
	# A slice that does not exist yet holds nothing.
	subagent_used_kb=0
	if [ "$subagent_current" != "[not set]" ] || [ -n "$subagent_cgroup" ]; then
		subagent_inactive= subagent_active= subagent_dirty= subagent_writeback=
		subagent_stat="${SUBAGENT_PLACE_ROOT:-}/sys/fs/cgroup$subagent_cgroup/memory.stat"
		if [ -n "$subagent_cgroup" ] && [ -r "$subagent_stat" ]; then
			while read -r subagent_key subagent_value; do
				case $subagent_key in
				inactive_file) subagent_inactive=$subagent_value ;;
				active_file) subagent_active=$subagent_value ;;
				file_dirty) subagent_dirty=$subagent_value ;;
				file_writeback) subagent_writeback=$subagent_value ;;
				esac
			done <"$subagent_stat"
		fi
		subagent_is_number "$subagent_current" && subagent_is_number "$subagent_inactive" && subagent_is_number "$subagent_active" &&
			subagent_is_number "$subagent_dirty" && subagent_is_number "$subagent_writeback" || return 0
		subagent_clean=$((subagent_inactive + subagent_active - subagent_dirty - subagent_writeback))
		[ "$subagent_clean" -ge 0 ] || subagent_clean=0
		subagent_used_kb=$((subagent_current / 1024 - subagent_clean / 1024))
		# The figures are read at different moments, so the cache can be the larger.
		[ "$subagent_used_kb" -ge 0 ] || subagent_used_kb=0
	fi
	subagent_ceiling_kb=$((subagent_total_kb * ` + strconv.Itoa(sharedCapPercent) + ` / 100))
	# MemAvailable already counts the file cache as free.
	subagent_cap_kb=$((subagent_used_kb + subagent_available_kb - subagent_total_kb * ` + strconv.Itoa(sharedReservePercent) + ` / 100))
	subagent_floor_kb=$((subagent_used_kb + ` + strconv.Itoa(subagentMemoryMinKB) + `))
	[ "$subagent_cap_kb" -le "$subagent_ceiling_kb" ] || subagent_cap_kb=$subagent_ceiling_kb
	[ "$subagent_cap_kb" -ge "$subagent_floor_kb" ] || subagent_cap_kb=$subagent_floor_kb
	subagent_shared_max=${subagent_cap_kb}K
}
# Probe before exec: after exec there is no way back to an uncapped start.
if command -v systemd-run >/dev/null 2>&1 &&
	command -v systemctl >/dev/null 2>&1 &&
	command -v timeout >/dev/null 2>&1 &&
	subagent_shared_cap &&
	timeout "$subagent_timeout" systemctl --user set-property --runtime ` + subagentSlice + ` MemoryMax=$subagent_shared_max MemorySwapMax=2G >/dev/null 2>&1; then
	# Older systemd-run lacks --expand-environment=no and rejects it, so ask before passing it.
	subagent_expand=
	case "$(timeout "$subagent_timeout" systemd-run --help 2>/dev/null)" in
	*--expand-environment*) subagent_expand=--expand-environment=no ;;
	esac
	# Each of these holds one option or nothing, so no shell needs to split them.
	subagent_tasks=--property=TasksMax=` + strconv.Itoa(subagentTasksMax) + `
	subagent_memory=--property=MemoryMax=${subagent_memory_kb}K
	# First with the limits per Subagent, then with the shared cap only.
	for subagent_warning in "" "[subagent] warning: the limits per Subagent are missing: systemd could not start a scope with them, so only the shared memory cap applies"; do
		if timeout "$subagent_timeout" systemd-run ` + subagentScopeArgs + ` $subagent_tasks $subagent_memory $subagent_expand -- /bin/sh -c true >/dev/null 2>&1; then
			[ -z "$subagent_warning" ] || printf "%s\n" "$subagent_warning" >&2
			exec systemd-run ` + subagentScopeArgs + ` $subagent_tasks $subagent_memory $subagent_expand -- "$@" "$prompt"
		fi
		subagent_tasks= subagent_memory=
	done
fi
printf "%s\n" "[subagent] warning: systemd-run or its user manager is unavailable; running without the Subagent task and memory limits" >&2
exec "$@" "$prompt"
`

var childScript = `
if ! prompt=$(cat "$1"); then
	printf "%s\n" "[subagent] cannot read prompt file: $1" >&2
	rm -f "$1"
	exit 1
fi
rm -f "$1"
` + shell.PathPrefix + `
unset ` + strings.Join(sessionUnsetVars(), " ") + `
export RECADO_ADDR="$0" RECADO_MANAGER="$2" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true GIT_TERMINAL_PROMPT=0 GIT_PAGER=cat PAGER=cat GH_PROMPT_DISABLED=1
shift 2
` + tmpdirScript + limitsScript

// sessionUnsetVars collects the session variables every default adapter
// exports, so a launched agent does not inherit the session that started it.
func sessionUnsetVars() []string {
	var names []string
	for _, h := range agentharness.Default() {
		if env, ok := h.(agentharness.SessionVars); ok {
			names = append(names, env.SessionVars()...)
		}
	}
	return names
}

type stringFlag struct {
	val string
	set bool
}

func (f *stringFlag) String() string { return f.val }

func (f *stringFlag) Set(v string) error {
	if v == "" {
		return errors.New("an empty value is not allowed")
	}
	f.val = v
	f.set = true
	return nil
}

type sessionFlag struct {
	stringFlag
}

func (f *sessionFlag) Set(v string) error {
	if strings.HasPrefix(v, "-") {
		return errors.New(`a --session value cannot start with "-" because Rex would read it as a flag`)
	}
	return f.stringFlag.Set(v)
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }

func (f *stringListFlag) Set(v string) error {
	if v == "" {
		return errors.New("an empty value is not allowed")
	}
	*f = append(*f, v)
	return nil
}

type launchOptions struct {
	stage   stringFlag
	axis    stringFlag
	item    stringFlag
	cwd     stringFlag
	harness stringFlag
	model   stringFlag
	effort  stringFlag
	host    stringFlag
	session sessionFlag
	files   stringListFlag
}

type launchResult struct {
	Name     string          `json:"name"`
	Window   string          `json:"window"`
	Block    string          `json:"block"`
	Report   string          `json:"report"`
	Fallback *fallbackRecord `json:"fallback,omitempty"`
}

func newLaunchResult(rec state.Record, fallback *fallbackRecord) launchResult {
	return launchResult{
		Name:     rec.Name,
		Window:   rec.Window,
		Block:    rec.Block,
		Report:   rec.Report,
		Fallback: fallback,
	}
}

type fallbackRecord struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

type launchTimings struct {
	pollInterval    time.Duration
	startupPolls    int
	briefPolls      int
	registerTimeout time.Duration
}

func readLaunchTimings() launchTimings {
	return launchTimings{
		pollInterval:    time.Duration(util.EnvInt("SUBAGENT_POLL_MS", 250, 0)) * time.Millisecond,
		startupPolls:    util.EnvInt("SUBAGENT_STARTUP_POLLS", 12, 0),
		briefPolls:      util.EnvInt("SUBAGENT_BRIEF_POLLS", 40, 0),
		registerTimeout: time.Duration(util.EnvInt("SUBAGENT_REGISTER_TIMEOUT_MS", 30000, 0)) * time.Millisecond,
	}
}

func parseLaunchArgs(args []string) (launchOptions, bool, error) {
	var opts launchOptions
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.Var(&opts.stage, "stage", "")
	fs.Var(&opts.axis, "axis", "")
	fs.Var(&opts.item, "item", "")
	fs.Var(&opts.cwd, "cwd", "")
	fs.Var(&opts.harness, "harness", "")
	fs.Var(&opts.model, "model", "")
	fs.Var(&opts.effort, "effort", "")
	fs.Var(&opts.host, "host", "")
	fs.Var(&opts.session, "session", "")
	fs.Var(&opts.files, "file", "")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, err
	}
	if fs.NArg() > 0 {
		return opts, false, fmt.Errorf("launch: unexpected argument: %s", fs.Arg(0))
	}
	return opts, false, nil
}

func runLaunch(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	opts, showHelp, err := parseLaunchArgs(args)
	if err != nil {
		return err
	}
	if showHelp {
		_, err := io.WriteString(stdout, Usage)
		return err
	}
	if opts.item.val == "" {
		return errors.New("launch needs --item")
	}

	stageEntry, profile, chosen, err := resolveProfile(opts)
	if err != nil {
		return err
	}

	rawBrief, err := io.ReadAll(stdin)
	if err != nil {
		return fmt.Errorf("read brief: %w", err)
	}
	if bytes.IndexByte(rawBrief, 0) >= 0 {
		return errors.New("the brief on stdin contains a NUL byte")
	}
	brief := strings.TrimRight(string(rawBrief), "\n")
	if strings.TrimSpace(brief) == "" {
		return errors.New("the brief on stdin is empty; pass it with < brief.md")
	}

	attachments := []attachment.Attachment(nil)
	if len(opts.files) > 0 {
		launchDir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("cannot resolve launch directory: %w", err)
		}
		attachments, err = attachment.Read(opts.files, launchDir)
		if err != nil {
			return err
		}
	}

	rec := state.Record{
		Stage: opts.stage.val,
		Axis:  opts.axis.val,
		Item:  opts.item.val,
	}

	rec.Host, err = resolveTargetHost(ctx, opts)
	if err != nil {
		return err
	}

	localCWD, err := resolvePhysicalDir(opts.cwd.val)
	if err != nil {
		return err
	}
	localMain := mainCheckout(ctx, localCWD)
	if commit, ok := gitRefCommit(ctx, localCWD, "HEAD"); ok {
		rec.Base = commit
	}

	target := remote.Open(rec.Host, localCWD, localMain, opts.session.val)
	if err := target.ValidateLocal(stageEntry.Skills); err != nil {
		return err
	}

	fallback, err := preflightWithFallback(ctx, stderr, &profile, chosen, opts.effort.set)
	if err != nil {
		return err
	}

	rexClient, err := rex.Find()
	if err != nil {
		return err
	}
	resolve := caller.Current()
	self, err := recado.Whoami(resolve)
	if err != nil {
		return err
	}
	rec.Caller, err = target.CheckCaller(ctx, rexClient, self, resolve)
	if err != nil {
		return err
	}

	rec.Name = launchName(rec.Stage)

	windowOpened := false
	defer func() {
		if !windowOpened {
			if err := target.Cleanup(); err != nil {
				fmt.Fprintf(stderr, "[subagent] %v\n", err)
			}
		}
	}()

	// Catch termination signals from workspace setup until the window is open
	// so remote resources and unrecorded prompt files are cleaned up on abort,
	// while stdin brief reads retain OS default signal termination.
	sigCtx, stop := catchSignals(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	prep, err := target.Prepare(sigCtx, rexClient, rec.Name, stageEntry.Skills, attachments)
	if err != nil {
		return err
	}
	if rec.Host != "local" && !prep.RecadoAttachesReport {
		fmt.Fprintf(stderr, "[subagent] recado on %s cannot attach reports; update recado there to get reports attached\n", rec.Host)
	}
	rec.CWD = prep.CWD
	rec.Main = prep.Main
	rec.RemoteFiles = prep.AttachmentsDir

	l := &launch{rexClient: rexClient, store: state.Open(), stderr: stderr, target: target, rec: &rec}
	promptPath, removePrompt, opened, err := l.openAndRecord(sigCtx, profile, stageEntry.Role, prep.Skills, brief, prep.Session, prep.Attachments, prep.RecadoAttachesReport)
	windowOpened = opened
	if err != nil {
		return err
	}
	stop()

	if err := l.confirmStart(ctx, promptPath, removePrompt, readLaunchTimings()); err != nil {
		return err
	}

	return json.NewEncoder(stdout).Encode(newLaunchResult(rec, fallback))
}

func catchSignals(ctx context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
	caught := make([]os.Signal, 0, len(signals))
	for _, sig := range signals {
		if sysSig, ok := sig.(syscall.Signal); ok && signal.Ignored(sysSig) {
			continue
		}
		caught = append(caught, sig)
	}
	if len(caught) == 0 {
		// NotifyContext with no signals catches every signal; catch none instead.
		return ctx, func() {}
	}
	return signal.NotifyContext(ctx, caught...)
}

func resolveProfile(opts launchOptions) (catalog.StageEntry, catalog.Profile, bool, error) {
	stageEntry, err := catalog.LookupStage(opts.stage.val, opts.axis.val, opts.axis.set)
	if err != nil {
		return catalog.StageEntry{}, catalog.Profile{}, false, err
	}

	var profile catalog.Profile
	if opts.stage.val != "" {
		profile, _ = catalog.LookupProfile(stageEntry.ModelRole)
	} else {
		stageEntry.Role = catalog.AdhocRole
		profile, _ = catalog.LookupProfile("builder")
	}

	overrideModelRole := false

	if opts.model.set {
		if p, ok := catalog.LookupProfile(opts.model.val); ok {
			profile = p
			overrideModelRole = true
		} else if catalog.ValidModelValue(opts.model.val) {
			profile.Model = opts.model.val
		} else {
			return catalog.StageEntry{}, catalog.Profile{}, false, fmt.Errorf("--model takes a role (builder, writer, critic) or a non-empty model id without whitespace, not %s", opts.model.val)
		}
	}

	if opts.harness.set {
		if harness.Known(opts.harness.val) {
			profile.Harness = opts.harness.val
		} else {
			return catalog.StageEntry{}, catalog.Profile{}, false, fmt.Errorf("--harness takes %s, not %s", harness.Names(), opts.harness.val)
		}
	}

	if opts.effort.set {
		if catalog.KnownEffort(opts.effort.val) {
			profile.Effort = opts.effort.val
		} else {
			return catalog.StageEntry{}, catalog.Profile{}, false, fmt.Errorf("--effort takes off, minimal, low, medium, high, xhigh, or max, not %s", opts.effort.val)
		}
	}

	chosen := opts.harness.set || (opts.model.set && !overrideModelRole)
	return stageEntry, profile, chosen, nil
}

func resolveTargetHost(ctx context.Context, opts launchOptions) (string, error) {
	if opts.host.set {
		return opts.host.val, nil
	}
	res, err := placement.Place(ctx)
	if err != nil {
		return "", err
	}
	if res.Host == "" {
		if res.Reason == "" {
			return "", errors.New("placement failed")
		}
		return "", errors.New(res.Reason)
	}
	return res.Host, nil
}

func preflightWithFallback(ctx context.Context, stderr io.Writer, profile *catalog.Profile, chosen, effortOverride bool) (*fallbackRecord, error) {
	var fallback *fallbackRecord
	reason := harness.Preflight(ctx, profile.Harness, profile.Model)
	if reason != "" && !chosen && profile.Fallback != nil {
		from := profile.String()
		profile.Harness = profile.Fallback.Harness
		profile.Model = profile.Fallback.Model
		if !effortOverride {
			profile.Effort = profile.Fallback.Effort
		}
		to := profile.String()
		fallback = &fallbackRecord{
			From:   from,
			To:     to,
			Reason: reason,
		}
		fmt.Fprintf(stderr, "[subagent] %s; falling back to %s\n", reason, to)
		reason = harness.Preflight(ctx, profile.Harness, profile.Model)
	}
	if reason != "" {
		if chosen && profile.Fallback != nil {
			reason += " (chosen on the command line, not replaced by the fallback)"
		}
		return nil, fmt.Errorf("harness preflight failed: %s", reason)
	}
	return fallback, nil
}

func launchName(stage string) string {
	if stage == "" {
		stage = "adhoc"
	}
	taken := map[string]struct{}{}
	if recs, err := state.Open().List(); err == nil {
		for _, rec := range recs {
			if suffix, ok := state.SubagentSuffix(rec.Name); ok {
				taken[suffix] = struct{}{}
			}
		}
	}
	for {
		var b [state.SuffixLen]byte
		rand.Read(b[:])
		for i := range b {
			b[i] = state.SuffixAlphabet[int(b[i])%len(state.SuffixAlphabet)]
		}
		suffix := string(b[:])
		if _, exists := taken[suffix]; !exists {
			return "subagent-" + stage + "-" + suffix
		}
	}
}

func launchTag(rec state.Record) string {
	if rec.Stage != "" {
		return fmt.Sprintf("%s · %s · %s", rec.Name, rec.Item, stageLabel(rec.Stage, rec.Axis))
	}
	return fmt.Sprintf("%s · %s", rec.Name, rec.Item)
}

func reportBaseName(rec state.Record) string {
	if rec.Stage == "" {
		return rec.Item
	}
	name := rec.Item + "-" + rec.Stage
	if rec.Axis != "" {
		name += "-" + rec.Axis
	}
	return name
}

type launch struct {
	rexClient *rex.Client
	store     *state.Store
	stderr    io.Writer
	target    remote.Target
	rec       *state.Record
}

func (l *launch) openAndRecord(sigCtx context.Context, profile catalog.Profile, role, skillsText, brief, rexSession string, attachments []remote.PlacedAttachment, attachReport bool) (string, func(), bool, error) {
	rec := l.rec
	var removePrompt func()
	keepPrompt := false
	defer func() {
		if removePrompt != nil && !keepPrompt {
			removePrompt()
		}
	}()
	release, err := state.LockLaunches(sigCtx)
	if err != nil {
		return "", nil, false, err
	}
	defer release()

	windowTimeout := windowExistsTimeout()
	workTimeout := state.LockHoldTimeout() - windowTimeout
	if workTimeout < time.Millisecond {
		workTimeout = time.Millisecond
	}
	workCtx, cancelWork := context.WithTimeout(sigCtx, workTimeout)
	defer cancelWork()

	baseName := reportBaseName(*rec)
	rec.Report, err = pickReportPath(l.store, filepath.Join(rec.Main, ".agents", "reports"), baseName)
	if err != nil {
		return "", nil, false, err
	}

	rec.RemoteReport, err = l.target.RemoteReport(workCtx, l.store, baseName)
	if err != nil {
		return "", nil, false, lockedWorkError(workCtx, rec.Host, workTimeout, err)
	}

	prompt := buildPrompt(*rec, role, skillsText, cmp.Or(rec.RemoteReport, rec.Report), brief, attachments, attachReport)

	agentCmd, err := harness.Command(profile.Harness, role, profile.Model, profile.Effort, rec.CWD)
	if err != nil {
		return "", nil, false, err
	}
	fmt.Fprintf(l.stderr, "[subagent] %s harness %s model %s effort %s\n", rec.Name, profile.Harness, profile.Model, profile.Effort)

	promptPath, promptRemover, err := l.target.WritePrompt(workCtx, rec.Name, prompt)
	if err != nil {
		return "", nil, false, lockedWorkError(workCtx, rec.Host, workTimeout, err)
	}
	removePrompt = promptRemover

	launchCmd := slices.Concat(l.target.Shell(), []string{childScript, rec.Name, promptPath, rec.Caller}, agentCmd)
	rec.Window, rec.Block, err = l.rexClient.WindowNew(workCtx, rec.Host, rexSession, rec.Name, rec.CWD, launchCmd)
	if err != nil {
		if errors.Is(err, rex.ErrWindowNewOutput) {
			keepPrompt = true
			return "", nil, true, fmt.Errorf("%w (%s)", err, l.target.KeptPromptNote(promptPath))
		}
		err = lockedWorkError(workCtx, rec.Host, workTimeout, err)
		exists, queryErr := windowExistsAfterFailure(l.rexClient, rec.Host, rexSession, rec.Name, windowTimeout)
		if exists || queryErr != nil {
			keepPrompt = true
			reason := fmt.Sprintf("cannot confirm with Rex that window %s is closed on %s: %v", rec.Name, rec.Host, queryErr)
			if exists {
				reason = fmt.Sprintf("window %s is still open on %s", rec.Name, rec.Host)
			}
			return "", nil, true, fmt.Errorf("%w\n%s; %s", err, reason, l.target.KeptPromptNote(promptPath))
		}
		return "", nil, false, err
	}
	keepPrompt = true
	fmt.Fprintf(l.stderr, "[subagent] %s window %s block %s\n", rec.Name, rec.Window, rec.Block)

	if writeErr := l.store.Write(*rec); writeErr != nil {
		fmt.Fprintf(l.stderr, "[subagent] cannot record %s; close cannot reap it\n", rec.Window)
	}

	return promptPath, removePrompt, true, nil
}

func windowExistsAfterFailure(rexClient *rex.Client, host, session, name string, timeout time.Duration) (bool, error) {
	bgCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return rexClient.WindowExists(bgCtx, host, session, name)
}

func windowExistsTimeout() time.Duration {
	return time.Duration(util.EnvInt("SUBAGENT_WINDOW_EXISTS_MS", 10000, 1)) * time.Millisecond
}

func lockedWorkError(ctx context.Context, host string, timeout time.Duration, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("work under the launch lock timed out: machine %s did not answer within %s: %w", host, timeout, err)
	}
	return err
}

func (l *launch) confirmStart(ctx context.Context, promptPath string, removePrompt func(), timings launchTimings) error {
	rec := *l.rec
	startFailed := poll.Poll(ctx, timings.pollInterval, timings.startupPolls, func() bool {
		st, _ := l.rexClient.Alive(ctx, rec.Host, rec.Block)
		return st != rex.StatusRunning
	})
	if startFailed {
		removePrompt()
		if tail := l.rexClient.CaptureTail(ctx, rec.Host, rec.Block, 15); tail != "" {
			fmt.Fprintln(l.stderr, tail)
		}
		return fmt.Errorf("agent start failed for %s; window %s is left open", rec.Name, rec.Window)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if !poll.Poll(ctx, timings.pollInterval, timings.briefPolls, func() bool {
		return l.target.PromptRead(ctx, promptPath)
	}) {
		return fmt.Errorf("cannot confirm that %s read its brief; window %s is left open", rec.Name, rec.Window)
	}

	_ = l.store.MarkBriefRead(rec.Window)
	if err := l.target.AfterBriefRead(ctx, rec); err != nil {
		return err
	}
	l.warnIfUnregistered(ctx, timings)
	return nil
}

func (l *launch) warnIfUnregistered(ctx context.Context, timings launchTimings) {
	rec := *l.rec
	checkCtx, cancel := context.WithTimeout(ctx, timings.registerTimeout)
	defer cancel()
	everSucceeded := false
	var lastErr error
	for {
		_, ok, err := recado.AgentStateChecked(checkCtx, rec.Name, rec.Host)
		if err != nil {
			if checkCtx.Err() == nil || ctx.Err() != nil {
				lastErr = err
			} else if lastErr == nil {
				lastErr = fmt.Errorf("recado agents did not finish within %s", timings.registerTimeout)
			}
		} else {
			everSucceeded = true
			lastErr = nil
			if ok {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		if checkCtx.Err() != nil {
			break
		}
		if timings.pollInterval > 0 {
			timer := time.NewTimer(timings.pollInterval)
			select {
			case <-checkCtx.Done():
				timer.Stop()
				break
			case <-timer.C:
			}
			if checkCtx.Err() != nil {
				break
			}
		} else if checkCtx.Err() != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	if everSucceeded {
		fmt.Fprintf(l.stderr, "[subagent] %s window %s on %s hasn't registered with recado; messages can't reach it; look at the window\n", rec.Name, rec.Window, rec.Host)
		return
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no successful recado agents call within %s", timings.registerTimeout)
	}
	fmt.Fprintf(l.stderr, "[subagent] %s window %s on %s registration check failed: %v\n", rec.Name, rec.Window, rec.Host, lastErr)
}

func resolvePhysicalDir(dir string) (string, error) {
	target := dir
	if target == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("cwd is not a directory: %w", err)
		}
		target = wd
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("cwd is not a directory: %s", target)
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("cwd is not a directory: %s", target)
	}
	return util.PhysicalDir(abs), nil
}

func mainCheckout(ctx context.Context, dir string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	common := strings.TrimRight(string(out), "\r\n")
	if common == "" {
		return ""
	}
	return util.PhysicalDir(filepath.Dir(filepath.Clean(common)))
}

func pickReportPath(store *state.Store, reportDir, reportName string) (string, error) {
	records, err := store.List()
	if err != nil {
		return "", err
	}
	used := make(map[string]bool, len(records))
	for _, rec := range records {
		if rec.Report != "" {
			used[rec.Report] = true
		}
	}
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return "", err
	}
	for round := 1; ; round++ {
		name := reportName + ".md"
		if round > 1 {
			name = fmt.Sprintf("%s-r%d.md", reportName, round)
		}
		candidate := filepath.Join(reportDir, name)
		if used[candidate] {
			continue
		}
		if _, err := os.Stat(candidate); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return candidate, nil
	}
}

const promptTemplate = `%s

You are %s. Start every message to the caller with [%s], exactly as written here; it is the [TAG] in the commands below.%s
Write your full report to %s; the completion report is one line pointing at it.
Report through recado to %s (` + "`$RECADO_MANAGER`" + ` in your environment). Its send and ask commands below are the complete route. Ask if the reporting command fails.
Run these exact commands to report and to ask (the address and tag are already filled in; never retype them):
%s "[%s] TASK COMPLETE: <one line>"
recado ask "$RECADO_MANAGER" "[%s] QUESTION: <question>"%s

%s

%s`

func buildPrompt(rec state.Record, role, skills, reportPath, brief string, attachments []remote.PlacedAttachment, attachReport bool) string {
	meta := []string{"item=" + rec.Item}
	if rec.Stage != "" {
		meta = append(meta, "stage="+rec.Stage)
	}
	if rec.Axis != "" {
		meta = append(meta, "axis="+rec.Axis)
	}
	meta = append(meta, "report="+rec.Report)

	sendCmd := `recado send "$RECADO_MANAGER" --kind complete`
	for _, m := range meta {
		sendCmd += " --meta " + shell.Quote(m)
	}
	attachNote := ""
	if attachReport && rec.RemoteReport != "" {
		sendCmd += " --file " + shell.Quote(rec.RemoteReport)
		attachNote = "\nThe --meta report= path is on the launching machine, where fetch and wait copy the report; the completion command attaches the report itself, and fails when the report file is missing, so write it first."
	}

	skillsBlock := ""
	if skills != "" {
		skillsBlock = "\nRead and follow these skills:\n" + skills
	}

	tag := launchTag(rec)
	escapedTag := doubleQuoteEscape(tag)
	rules := catalog.StageRules
	if rec.Stage == "" {
		rules = catalog.AdhocRules
	}

	briefSection := brief
	if len(attachments) > 0 {
		var list strings.Builder
		list.WriteString("Attachments on this machine:\n")
		for _, attachment := range attachments {
			fmt.Fprintf(&list, "%s \u2192 %s\n", attachment.Passed, attachment.Path)
		}
		briefSection = list.String() + "\n" + brief
	}

	return fmt.Sprintf(
		promptTemplate,
		role,
		tag,
		tag,
		skillsBlock,
		reportPath,
		rec.Caller,
		sendCmd,
		escapedTag,
		escapedTag,
		attachNote,
		rules,
		briefSection,
	)
}

var dqReplacer = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	`$`, `\$`,
	"`", "\\`",
)

func doubleQuoteEscape(s string) string {
	return dqReplacer.Replace(s)
}
