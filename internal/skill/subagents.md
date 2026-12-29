# recado subagent

Launch a Subagent in its own Rex window, exchange messages over recado until you
accept its work, then check, fetch, and close it. Run `recado skill` for the
messages guide, and `recado subagent --help` for the full flag reference.

## Requirements

- Launch from a Rex terminal, or pass `--session NAME` to name (and create
  when missing) the Rex session on the target Host and launch from outside
  Rex. Without `--session`, a local launch needs a Rex terminal and fails with
  `REX_BLOCK is not set; run from a Rex terminal or pass --session NAME`; a
  remote launch uses the remote `subagents` session.
- Configure any remote Machine as an ssh machine in `machines.toml` before
  targeting it.
- Use `rex capture -s BLOCK -b BLOCK` to inspect a window, or
  `REX_BLOCK= rex window close WINDOW` to close one that `recado subagent ls`
  marks `untracked`. Add `-S MACHINE` after `rex` when the window is on a remote
  Machine. Inside Rex, `rex` looks only in your own session without the
  `-s BLOCK` or the `REX_BLOCK=` shown here.

## Launch

Pass the brief on stdin. The Subagent starts cold, so include the goal, relevant
paths, constraints, and what done looks like.

```sh
recado subagent launch --item auth-fix --cwd /path/to/worktree --file notes.md <<'EOF'
Fix token refresh expiry in internal/auth/token.go.
See the attached notes.md for the failing case.
Done when go test ./internal/auth/... passes and the fix is committed.
EOF
```

- `--item` is required. Use a distinct value for each parallel Subagent.
- `--cwd` sets the working directory and defaults to the current directory.
  Commit any files a remote Subagent needs, because it runs in its own worktree
  on that Machine on a new branch named `NAME` from the last commit of `--cwd`.
- `--host` runs on a specific Machine or `local` and skips Placement. Without
  it, Placement picks the Machine.
- `--session NAME` names the Rex session on the target Host where the window
  opens, creating it when missing. A new local session starts in the main
  checkout, not `--cwd`. It works outside a Rex terminal, and inside one it
  wins over the caller's session. Without it, a local launch uses the caller's
  session and a remote launch uses `subagents`.
- `--file` attaches a readable file outside the repo's commits so a remote
  Subagent can open it. Repeat `--file` for multiple files.
- `--stage` is optional. Omit it for an ad-hoc Subagent with the `builder`
  profile, or run `recado subagent stages` to see available stages and `--axis`.
- `--harness`, `--model`, and `--effort` override the profile. See
  `recado subagent --help` for model formats, roles, and preflight fallback.

`launch` prints JSON with `name`, `window`, `block`, and `report`, plus
`fallback` if preflight switched profiles. Keep `name`, `window`, and `block`.
If `launch` fails after opening a window, it leaves the window open. Close it
with `recado subagent close WINDOW`, or, when `recado subagent ls` marks it
`untracked`, `REX_BLOCK= rex [-S MACHINE] window close WINDOW`, before
relaunching.

## Messages

Every message from a Subagent starts with its tag, either
`[subagent-<stage>-<suffix> · <item> · <stage>[ <axis>]]` for a stage launch or
`[subagent-adhoc-<suffix> · <item>]` for an ad-hoc launch, where `<suffix>` is
6 random lowercase letters or digits. Match each message to
its Subagent by that tag.

- `TASK COMPLETE: <summary>`. The work is done. Read the report file for detail.
  A remote Subagent's `TASK COMPLETE` attaches its report.
- `QUESTION: <question>`. The Subagent is waiting. Answer with
  `recado reply ID "ANSWER"`, where `ID` is the message id from the question.

Send follow-ups with `recado send NAME "MESSAGE"` for a local Subagent, or
`recado send recado://MACHINE/NAME "MESSAGE"` for a remote one. Run
`recado subagent ls` to find each Subagent's Machine. Each follow-up earns a
fresh `TASK COMPLETE`.

## Waiting

End your turn after a launch or a message. The Subagent's message resumes you.
Check `recado inbox` only on session start, after compaction, or on a
user-initiated turn. Do not poll in a loop.

Run `recado subagent wait WINDOW|NAME` as a background command to guard against
a Subagent writing its report and going idle without waking you. Act on the
JSON `reason` it prints:

- `complete`, `idle`, or `exited`. The report exists. On `complete`, `message`
  carries the completion message's short id and `text` the message itself (both
  absent for every other reason). In Claude Code, a completion `wait` reported
  won't arrive again as a message, unless a delivery had already taken it. In
  other harnesses it still arrives. `wait` finds completions already read too,
  so after a follow-up pass `--after ID` with the previous `message` id.
  Completions up to and including ID are ignored; only a later completion from
  the same Subagent ends `wait`. An ID matching no completion of that Subagent
  is an error. The existing report is from before the follow-up, so `idle` still
  waits for the agent to stay idle for `--idle-seconds`. Check `env_problems`,
  read the report, then accept or send a follow-up. No follow-up is possible
  after `exited`. After a follow-up, only a fresh `TASK COMPLETE` means done. On
  `idle` without one, inspect the window with
  `rex [-S MACHINE] capture -s BLOCK -b BLOCK`.
- `harness-error`. Read `line` in the JSON. It ends `wait` before the first
  report, and for an Antigravity `Quota limit reached` dialog also after a
  report. For a folder-trust prompt, ask the user to approve it in the window
  and run `wait` again. Otherwise close the window and relaunch or report the
  block.
- `stalled`, local only and before the first report. No worktree file changed in
  the stall window. Inspect with `rex capture -s BLOCK -b BLOCK` before closing,
  because a long read looks the same.

For the Antigravity `Quota limit reached` dialog, `wait` ends at once even if
`recado agents` reports the Subagent busy. Once quota is back, dismiss it with
`rex [-S MACHINE] send-key -s BLOCK -b BLOCK escape`; never press Enter, because
Enter picks the paid upgrade. Then type a line in its terminal: `recado send`
messages do not reach it there.

If `wait` exits 1 without JSON, read its error. `exited without writing report`
means close and relaunch. `unreachable` means the Subagent may still be working,
so check the Machine or window before relaunching. A Subagent waiting on a user
approval also sits in its window. Tell the user to answer it there.

## Finishing

Finish a Subagent in this order:

1. Run `recado subagent check NAME [-- GATE COMMAND...]`. It prints the first
   12 lines of the report, commits and diff stat since launch, uncommitted
   files, and the gate result. `check` prints evidence and decides nothing. For
   a remote Subagent, `check` fetches its branch and report first.
2. Read the report and evidence. Send a follow-up if changes or commits remain,
   or accept the work.
3. For a remote Subagent, run `recado subagent fetch NAME` if new commits landed
   after `check`, then merge local branch `NAME` into your checkout. If the
   Subagent left its branch, its extra commits land on local branch `NAME-head`.
4. Run `recado subagent close NAME`. On a remote Machine, `close` closes the
   window and removes the remote worktree, branch, and copied launch files.

`close` refuses remote removal when commits are unfetched, files are
uncommitted, or the branch moved. The window still closes, and the error prints
how to keep or discard the work. Inspect any listed files before discarding
them, then run `recado subagent close NAME` again.

## Listing and placement

Run `recado subagent ls` to list open Subagents on this Machine and every ssh
Machine in `machines.toml`. Do not count `recado agents`, because it includes
agents from other projects.

Run `recado subagent place` to see each Machine's status and either the chosen
Machine or a `wait:` reason. When no Machine has room, `recado subagent launch`
prints that `wait:` reason, exits non-zero, and opens no window. End your turn
and retry once one of your Subagents finishes. When none of the open Subagents
is yours, start one background guard and end your turn:

```sh
until recado subagent place >/dev/null; do sleep 30; done
```

Placement budgets 3 GB per Subagent: a new launch needs 3 GB, and each open
Subagent charges 3 GB minus its measured block RSS, after a 15% memory reserve.

Subagent limits need a Linux Machine with a working systemd user manager; macOS
has no limits. Each launch applies these limits:

- Each Subagent gets 1024 tasks and a memory limit of 25% of the Machine's RAM,
  at least 3 GB. systemd counts threads as tasks.
- At the task limit, starting a process fails with an ordinary error such as
  `Resource temporarily unavailable`. The Subagent can stop what it started and
  carry on.
- At the memory limit, the kernel kills a process of that Subagent, usually the
  largest. That command ends with signal 9 and exit status 137. The rest of the
  Subagent keeps running where the kernel's choice allows it, and other
  Subagents are not touched. Files in a RAM-backed folder such as `/tmp` can
  count as the Subagent's memory.
- All Subagents together share 2 GB of swap and a shared memory cap set at each
  launch. That cap is the lower of 60% of RAM and what the Subagents use plus
  what the Machine has available, minus the 15% reserve. It is never set below
  what the Subagents use plus 3 GB. Their use does not count file cache already
  written to disk, which the kernel frees before it kills anything; it cannot
  free the rest in time. On a small Machine, the shared cap can be lower than a
  Subagent's own limit.
- When an older systemd rejects the limits per Subagent, the launch runs with
  the shared cap only. When `systemd-run`, its user manager, or `timeout` is
  absent or fails, or a manager step takes over 5 seconds, the launch runs
  without limits. Either way, it prints one warning on stderr.

Each Subagent gets `TMPDIR` at `~/.cache/recado/tmp/<suffix>` on its Machine,
where `<suffix>` is the 6 characters ending its name; `recado subagent close`
deletes it.
