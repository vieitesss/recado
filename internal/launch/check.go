package launch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/launch/remote"
	"github.com/vieitesss/recado/internal/launch/state"
)

type checkOptions struct {
	target  string
	base    string
	baseSet bool
	gate    []string
	help    bool
}

func parseCheckArgs(args []string) (checkOptions, error) {
	var opts checkOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			opts.gate = append([]string(nil), args[i+1:]...)
			return opts, nil
		}
		if arg == "-h" || arg == "--help" {
			opts.help = true
			return opts, nil
		}
		if strings.HasPrefix(arg, "-") {
			flag, val, hasEq := strings.Cut(arg, "=")
			if flag != "--base" {
				return opts, fmt.Errorf("check: unexpected option: %s", arg)
			}
			if !hasEq {
				if i+1 >= len(args) {
					return opts, fmt.Errorf("check: --base needs a REF")
				}
				i++
				val = args[i]
			}
			if val == "" || strings.HasPrefix(val, "-") {
				return opts, fmt.Errorf("check: --base needs a REF, not %s", val)
			}
			opts.base = val
			opts.baseSet = true
			continue
		}
		if opts.target != "" {
			return opts, fmt.Errorf("check: unexpected argument: %s", arg)
		}
		opts.target = arg
	}
	return opts, nil
}

func runCheck(ctx context.Context, args []string, stdout, errOut io.Writer) (int, error) {
	opts, err := parseCheckArgs(args)
	if err != nil {
		return 0, err
	}
	if opts.help {
		_, err := io.WriteString(stdout, Usage)
		return 0, err
	}
	if opts.target == "" {
		return 0, errors.New("check needs a NAME or WINDOW")
	}
	ctx, stop := catchSignals(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	rec, _, ok, err := state.Open().Resolve(opts.target)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no Subagent or window named %s", opts.target)
	}

	isRemote := rec.Host != "local"
	var outcome fetchOutcome
	if isRemote {
		outcome, err = fetchRemoteRecord(ctx, errOut, rec)
		if err != nil {
			return 0, err
		}
		if outcome.worktreeStatus == "wt-missing" {
			return 0, fmt.Errorf("missing worktree for %s on %s: %s", rec.Name, rec.Host, rec.CWD)
		}
		if !outcome.reportCopied {
			return 0, fmt.Errorf("missing report for %s on %s: %s", rec.Name, rec.Host, rec.RemoteReport)
		}
	}

	base := rec.Base
	if opts.baseSet {
		base = opts.base
	}
	if base == "" {
		return 0, fmt.Errorf("no base commit recorded for %s; pass --base REF", rec.Name)
	}

	report, err := readCheckReport(rec)
	if err != nil {
		return 0, err
	}
	if !isRemote {
		if rec.CWD == "" {
			return 0, fmt.Errorf("missing worktree for %s: no worktree recorded", rec.Name)
		}
		if info, err := os.Stat(rec.CWD); err != nil || !info.IsDir() {
			return 0, fmt.Errorf("missing worktree for %s: %s", rec.Name, rec.CWD)
		}
	}

	gitDir := rec.CWD
	targetRef := "HEAD"
	if isRemote {
		gitDir = rec.Main
		targetRef = "refs/heads/" + rec.Name
	}
	baseCommit, ok := gitRefCommit(ctx, gitDir, base)
	if !ok {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, gitOK := gitRefCommit(ctx, gitDir, "HEAD"); !gitOK {
			return 0, fmt.Errorf("worktree %s for %s is not a git checkout", gitDir, rec.Name)
		}
		return 0, fmt.Errorf("bad base %s for %s: not a commit in %s", base, rec.Name, gitDir)
	}

	commitsOut, err := checkGit(ctx, gitDir, "log", "--oneline", baseCommit+".."+targetRef)
	if err != nil {
		return 0, fmt.Errorf("cannot read commits for %s: %w", rec.Name, err)
	}
	commits := strings.TrimRight(string(commitsOut), "\r\n")
	diffStat := ""
	if commits != "" {
		out, err := checkGit(ctx, gitDir, "diff", "--stat", baseCommit+"..."+targetRef)
		if err != nil {
			return 0, fmt.Errorf("cannot read diff stat for %s: %w", rec.Name, err)
		}
		diffStat = strings.TrimRight(string(out), "\r\n")
	}
	dirty := ""
	if isRemote {
		lines, err := outcome.conn.DirtyWorktree(ctx, rec.CWD)
		if err != nil {
			return 0, fmt.Errorf("ssh %s failed while reading uncommitted files in %s: %w", rec.Host, rec.CWD, err)
		}
		dirty = strings.Join(lines, "\n")
	} else {
		dirtyOut, err := checkGit(ctx, rec.CWD, "status", "--porcelain", "--untracked-files=normal")
		if err != nil {
			return 0, fmt.Errorf("cannot read uncommitted files for %s: %w", rec.Name, err)
		}
		dirty = strings.TrimRight(string(dirtyOut), "\r\n")
	}

	fmt.Fprintf(stdout, "== report ==\n%s\n", firstLines(report, 12))
	fmt.Fprintln(stdout, "== commits ==")
	if commits == "" {
		fmt.Fprintln(stdout, "no commits")
	} else {
		fmt.Fprintln(stdout, commits)
		fmt.Fprintln(stdout, "== diff stat ==")
		if diffStat != "" {
			fmt.Fprintln(stdout, diffStat)
		}
	}
	if dirty != "" {
		fmt.Fprintf(stdout, "== uncommitted (warning) ==\n%s\n", dirty)
	}
	fmt.Fprintln(stdout, "== gate ==")
	if len(opts.gate) == 0 {
		fmt.Fprintln(stdout, "gate: not run")
		return 0, nil
	}
	if isRemote {
		return runRemoteCheckGate(ctx, outcome.conn, rec, opts.gate, stdout)
	}
	return runCheckGate(ctx, rec, opts.gate, stdout)
}

func readCheckReport(rec state.Record) ([]byte, error) {
	if rec.Report == "" {
		return nil, fmt.Errorf("missing report for %s: no report path recorded", rec.Name)
	}
	data, err := os.ReadFile(rec.Report)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("missing report for %s: %s", rec.Name, rec.Report)
		}
		return nil, fmt.Errorf("cannot read report for %s: %s: %w", rec.Name, rec.Report, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, fmt.Errorf("empty report for %s: %s", rec.Name, rec.Report)
	}
	return data, nil
}

func firstLines(data []byte, n int) string {
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

func checkGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				return out, fmt.Errorf("%w: %s", err, msg)
			}
		}
		return out, err
	}
	return out, nil
}

func runRemoteCheckGate(ctx context.Context, conn remote.Conn, rec state.Record, argv []string, stdout io.Writer) (int, error) {
	logPath := gateLogPath(rec.Report)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("cannot write gate log %s: %w", logPath, err)
	}
	if ctx.Err() != nil {
		_ = logFile.Close()
		return 0, errors.New("check interrupted; gate stopped")
	}
	result, runErr := conn.RunGate(ctx, argv, rec.CWD, logFile)
	closeErr := logFile.Close()
	if runErr != nil {
		return 0, runErr
	}
	if closeErr != nil {
		return 0, fmt.Errorf("cannot write gate log %s: %w", logPath, closeErr)
	}
	if result.Interrupted {
		return 0, errors.New("check interrupted; gate stopped")
	}
	if result.ExitCode != 0 {
		tail, err := tailLines(logPath, 40)
		if err != nil {
			return 0, fmt.Errorf("cannot read gate log %s: %w", logPath, err)
		}
		fmt.Fprintf(stdout, "gate: failed (exit %d)\n", result.ExitCode)
		if strings.TrimSpace(tail) != "" {
			fmt.Fprintln(stdout, tail)
		}
		fmt.Fprintf(stdout, "gate log: %s\n", logPath)
		return 1, nil
	}
	if err := os.Remove(logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("cannot remove gate log %s: %w", logPath, err)
	}
	fmt.Fprintln(stdout, "gate: passed")
	return 0, nil
}

func runCheckGate(ctx context.Context, rec state.Record, argv []string, stdout io.Writer) (int, error) {
	logPath := gateLogPath(rec.Report)
	outcome := runGateProcess(ctx, argv, rec.CWD, logPath)
	if outcome.logErr != nil {
		return 0, fmt.Errorf("cannot write gate log %s: %w", logPath, outcome.logErr)
	}
	if outcome.interrupted {
		return 0, errors.New("check interrupted; gate stopped")
	}
	if outcome.startErr != nil {
		fmt.Fprintf(stdout, "gate: failed to start: %v\n", outcome.startErr)
		fmt.Fprintf(stdout, "gate log: %s\n", logPath)
		return 1, nil
	}
	if outcome.exitCode != 0 {
		tail, err := tailLines(logPath, 40)
		if err != nil {
			return 0, fmt.Errorf("cannot read gate log %s: %w", logPath, err)
		}
		fmt.Fprintf(stdout, "gate: failed (exit %d)\n", outcome.exitCode)
		if strings.TrimSpace(tail) != "" {
			fmt.Fprintln(stdout, tail)
		}
		fmt.Fprintf(stdout, "gate log: %s\n", logPath)
		return 1, nil
	}
	if err := os.Remove(logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("cannot remove gate log %s: %w", logPath, err)
	}
	fmt.Fprintln(stdout, "gate: passed")
	return 0, nil
}

func gateLogPath(report string) string {
	return strings.TrimSuffix(report, ".md") + "-gate.log"
}

type gateOutcome struct {
	exitCode    int
	interrupted bool
	logErr      error
	startErr    error
}

func runGateProcess(ctx context.Context, argv []string, dir, logPath string) gateOutcome {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return gateOutcome{logErr: err}
	}
	defer logFile.Close()
	if ctx.Err() != nil {
		return gateOutcome{interrupted: true}
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return gateOutcome{startErr: err}
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()

	select {
	case err := <-wait:
		return gateOutcome{exitCode: exitCodeOf(err)}
	case <-ctx.Done():
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		timer := time.NewTimer(200 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-wait:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		case <-timer.C:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-wait
		}
		return gateOutcome{interrupted: true}
	}
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if wait, ok := exitErr.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
			return 128 + int(wait.Signal())
		}
		return exitErr.ExitCode()
	}
	return -1
}

func tailLines(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	offset := info.Size()
	const chunk = 32 * 1024
	var data []byte
	for offset > 0 {
		readSize := int64(chunk)
		if readSize > offset {
			readSize = offset
		}
		offset -= readSize
		buf := make([]byte, readSize)
		if _, err := f.ReadAt(buf, offset); err != nil {
			return "", err
		}
		data = append(buf, data...)
		if bytes.Count(data, []byte("\n")) > n {
			break
		}
	}
	text := strings.TrimRight(string(data), "\r\n")
	if text == "" {
		return "", nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n"), nil
}
