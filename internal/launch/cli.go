// Package launch places and launches Subagents and gives each one its Address:
// the Launcher. Messaging never imports it, so that a messaging bug can never
// become a Launch.
package launch

import (
	"context"
	"fmt"
	"os"

	"github.com/vieitesss/recado/internal/launch/catalog"
)

// Usage is what `recado subagent help` prints.
const Usage = `Prepare and launch a Subagent in a Rex window.

Usage:
  recado subagent stages
      Print each Stage with its default harness, model, effort, fallback
      profile, and skills.

  recado subagent launch [--host HOST] [--stage STAGE [--axis AXIS]] --item ITEM [--cwd DIR]
                  [--session NAME] [--harness HARNESS] [--model ROLE|MODEL]
                  [--effort EFFORT] [--file PATH ...] < BRIEF
      Build the prompt, open a Rex window in the caller's session (or
      --session), and print {"name", "window", "block", "report"} as JSON. The
      brief comes on stdin.
      The name is subagent-<stage>-<suffix>, or subagent-adhoc-<suffix> without
      --stage, where <suffix> is 6 random lowercase letters or digits. After the
      brief is read, launch waits up to 30 seconds for the Subagent to register
      with recado on its Host; if it does not, it prints one warning naming the
      Subagent, window and Host and still exits 0. If that check itself fails,
      launch keeps polling until the timeout and warns that the check failed
      only if no call succeeded. SUBAGENT_POLL_MS sets the poll interval and
      SUBAGENT_REGISTER_TIMEOUT_MS sets that limit in milliseconds (default 30000).
      --host runs the Subagent on a recado ssh machine HOST, or local, and
          skips Placement; without it, Placement chooses the Host.
      --session names the Rex session on the target Host where the window
          opens, creating it when missing; a new local session starts in the
          main checkout, not --cwd. It works outside a Rex terminal (REX_BLOCK
          is not needed), and inside one it wins over the caller's session.
          Without it, a local launch uses the caller's session and needs a Rex
          terminal, and a remote launch uses subagents.
      --stage selects a Stage's skills, role prompt, and default model profile.
          Omit --stage for an ad-hoc Subagent with no Stage skills injected.
      A preflight runs before the window opens: when the resolved harness cannot
      work now (agy quota spent), the launch switches to the Stage's fallback
      profile, or fails with the reason when the Stage has none or the caller
      chose a harness or a model id. A fallback keeps an explicit --effort; a
      role given with --model only loads a profile, so it does not block one.
      A fallback is recorded: the JSON gains
      "fallback":{"from":"HARNESS/MODEL/EFFORT","to":...,"reason":...}.
      --axis is required by --stage review, and rejected otherwise.
      --cwd defaults to the current directory.
      --file repeats; each regular file is checked (readable, at most 5 MB
          total) before any Host or window is created. On a remote Host the
          files are copied to the recado state directory under
          files/<subagent-name>/ and listed in the prompt above the brief.
      --harness overrides the harness: pi, agy, claude, or opencode.
      --model takes a role (builder, writer, critic) to swap the whole profile,
          or a harness-appropriate model id (e.g. provider/model for pi/opencode,
          gemini-4-neon-high for agy, opus or claude-sonnet-4-6 for claude).
      --effort overrides the thinking effort:
          off, minimal, low, medium, high, xhigh, or max. agy ignores it:
          each agy model id carries its effort (gemini-4-neon-high).
      Runs .agents/worktree-setup if executable; a failing hook stops the launch.

  recado subagent wait WINDOW|NAME [--idle-seconds SECONDS] [--stall-seconds SECONDS] [--after ID]
      Wait until the window's report file is non-empty and either a completion
      message from the Subagent has arrived (reason complete, with "message"
      set to its short id and "text" to the message), the Subagent process
      exits, or the Subagent stays idle in recado agents for SECONDS (default
      60), and prints {"window", "name", "report", "reason", "env_problems"}
      as JSON. Run by the Claude Code agent the completion is addressed to,
      wait marks it read once printed, so it isn't delivered too, unless a
      delivery had already taken it. In other harnesses it is still delivered.
      "complete" finds completions already read and uses the latest;
      --after ID ignores completions up to and including ID (the "message" from
      an earlier wait) and accepts only a later completion from the same
      Subagent; an ID matching no completion of that Subagent is an error.
      The existing report is from before the follow-up, so idle still waits
      for --idle-seconds. "message" is present for reason complete only. It returns early with
      reason harness-error and the matching "line" when
      the window's final screen shows a quota, rate-limit, provider, network,
      or folder-trust error on a line the harness itself printed; ordinary
      work that merely contains such a word keeps the wait going. "line" is present for a
      harness-error result only. Before the report exists, it returns with
      reason stalled when no file in the Subagent's worktree has changed for
      --stall-seconds (default 1200; 0 turns it off): a tool call that hangs
      prints nothing and writes nothing, and would otherwise be waited on
      forever. For a remote Subagent the wait asks its Host, polls the remote
      report at most every 5 seconds while the local report is missing, copies
      it again before returning, and uses no stall detection. An unreachable
      Host counts as unknown, like an unreachable Rex.

  recado subagent fetch NAME
      Fetch a remote Subagent's branch from its Host into the local main checkout
      as a local branch of the same name, and copy its report back. A local
      Subagent says so and exits 0.

  recado subagent check NAME|WINDOW [--base REF] [-- GATE COMMAND...]
      Print the evidence a Manager needs to judge a Subagent's finished work:
      the first 12 lines of its report, its commits and diff stat since the base
      commit recorded at launch (or --base REF), any uncommitted files as a
      warning, and the gate result. The gate is the command after --, run
      directly with no shell in the Subagent's worktree, with no time limit;
      Ctrl-C or SIGTERM stops it and its children. Without a command it prints
      ` + "`gate: not run`" + `. A failed gate prints its exit code, the last 40 lines of
      its combined output, and the path of the full log next to the report
      (report path with .md replaced by -gate.log); only a failure keeps the log.
      Exits non-zero when the gate fails or evidence is missing. A remote
      Subagent is fetched first (updating its local branch and report), then
      its commits and diff stat come from that local branch, while uncommitted
      files and the gate run on its Host in the Subagent's worktree. Ctrl-C or
      SIGTERM stops a remote gate and its children on the Host too.

  recado subagent close WINDOW|NAME|recado://HOST/.../<name>
      Close the Subagent's Rex window, then stop the processes the window
      left running in its worktree (SIGINT, then SIGTERM after 3 seconds),
      printing every pid and command it stopped. Only that window's own process tree is stopped.
      A remote Subagent closes through rex -S HOST, then its remote worktree,
      branch and copied launch files are removed; removal is refused while the
      branch has commits not in the local repo or the worktree has uncommitted
      changes. It does not copy the report. recado://HOST/<name> is accepted
      for a known remote Host; unknown hosts are rejected.

  recado subagent ls
      List every open Subagent on this machine, then every Host in machines.toml
      over ssh: name, Stage (- when ad-hoc), item, window, caller, cwd, and Host.
      Subagents whose agent exited drop off; Rex windows titled subagent-* with
      no record show flagged untracked. An unreachable Host prints
      ` + "`HOST unreachable`" + `, and ls still exits 0.

  recado subagent place
      Measure the local Host and every ssh Host in machines.toml, print one
      status line per Host, and print the chosen Host or a wait: reason.

REX_BLOCK identifies the caller's Rex terminal (resolved via rex whoami), and recado whoami the caller's address; --session does not need REX_BLOCK or rex whoami.
`

// Main runs the launcher command args names, on the process's own standard
// streams, and returns its exit code.
func Main(args []string) int {
	if len(args) == 0 || args[0] == "" {
		fmt.Fprint(os.Stderr, Usage)
		return 2
	}
	code, err := run(context.Background(), args[0], args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "[subagent] %v\n", err)
		return 1
	}
	return code
}

func run(ctx context.Context, cmd string, args []string) (int, error) {
	switch cmd {
	case "stages", "ls", "place":
		if len(args) != 0 {
			return 0, fmt.Errorf("%s takes no arguments", cmd)
		}
	}
	switch cmd {
	case "stages":
		return 0, catalog.PrintStages(os.Stdout)
	case "launch":
		return 0, runLaunch(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	case "wait":
		return 0, runWait(ctx, args, os.Stdout)
	case "fetch":
		return 0, runFetch(ctx, os.Stderr, args)
	case "check":
		return runCheck(ctx, args, os.Stdout, os.Stderr)
	case "close":
		return 0, runClose(ctx, os.Stderr, args)
	case "ls":
		return 0, runLS(ctx, os.Stdout)
	case "place":
		return runPlace(ctx, os.Stdout)
	case "help", "-h", "--help":
		fmt.Fprint(os.Stdout, Usage)
		return 0, nil
	default:
		fmt.Fprint(os.Stderr, Usage)
		return 0, fmt.Errorf("unknown command: %s", cmd)
	}
}
