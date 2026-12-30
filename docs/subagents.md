# Subagents

`recado subagent` launches a Subagent in its own [Rex](https://www.superlogical.com/rex) window on this Machine or a remote SSH Machine, exchanges messages over recado until the work is done, and checks, fetches, and closes the Subagent.

Agents learn these commands from `recado skill subagents`. Run `recado subagent --help` for the full flag reference.

## Requirements

- **Rex terminal:** Launching Subagents requires [Rex](https://www.superlogical.com/rex). Launch from inside a Rex terminal, or pass `--session NAME` to target or create a Rex session from outside Rex. Without `--session`, a local launch uses your current Rex session and a remote launch uses the remote `subagents` session.
- **Remote Machines:** Configure any remote target as an `ssh` Machine in `machines.toml` first. See [Across machines](machines.md).

## Launch a Subagent

Pass the task brief on standard input. Because a Subagent starts cold, include the goal, relevant paths, constraints, and what done looks like:

```sh
recado subagent launch --item auth-fix --cwd /path/to/worktree --file notes.md <<'EOF'
Fix token refresh expiry in internal/auth/token.go.
See the attached notes.md for the failing case.
Done when go test ./internal/auth/... passes and the fix is committed.
EOF
```

Common flags:

| Flag | Purpose |
| --- | --- |
| `--item NAME` | Required. Unique label for each parallel Subagent. |
| `--cwd DIR` | Working directory (default: current directory). Remote Subagents run in a fresh worktree branched from the last commit of `--cwd`, so commit any files they need. |
| `--host MACHINE` | Run on a specific Machine or `local`, skipping Placement. |
| `--session NAME` | Target Rex session on the chosen Machine, creating it if missing. |
| `--file PATH` | Repeatable. Attach readable files outside the repo's commits so a remote Subagent can read them. |
| `--stage STAGE` | Optional workflow stage (`recado subagent stages` lists available stages and `--axis`). Omit for an ad-hoc Subagent with the `builder` profile. |
| `--harness`, `--model`, `--effort` | Override the profile's defaults. |

`launch` prints JSON containing `name`, `window`, `block`, and `report`, plus `fallback` if preflight switched profiles.

## Communicate and wait

Every message from a Subagent starts with its tag (`[subagent-<stage>-<suffix> · <item> · ...]` or `[subagent-adhoc-<suffix> · <item>]`).

- `TASK COMPLETE: <summary>` means the Subagent finished and wrote its report. A remote Subagent attaches its report file automatically.
- `QUESTION: <question>` means the Subagent needs an answer. Reply with `recado reply ID "answer"`.

Send follow-ups with `recado send NAME "message"` (local) or `recado send recado://MACHINE/NAME "message"` (remote). Each follow-up produces a fresh `TASK COMPLETE`.

To guard against a Subagent writing its report and going idle without waking its launcher, run `recado subagent wait WINDOW|NAME` as a background command. It prints a JSON `reason`:

- `complete`, `idle`, or `exited`: the report exists. After a follow-up, pass `--after ID` with the previous completion's short id so `wait` only ends on a newer completion.
- `harness-error`: the harness hit an error or prompt (such as a folder-trust dialog or quota limit). Check the JSON `line` field.
- `stalled`: local only, before the first report, when no worktree file changed within the stall window. Inspect the window with `rex capture -s BLOCK -b BLOCK` before closing.

## Check, fetch, and close

Finish a Subagent in order:

1. Run `recado subagent check NAME [-- GATE COMMAND...]` to print the report summary, commits, diff stat, uncommitted files, and optional gate result. For a remote Subagent, `check` fetches its branch and report first.
2. Send a follow-up if changes remain, or accept the work.
3. For a remote Subagent, run `recado subagent fetch NAME` if new commits landed after `check`, then merge local branch `NAME` into your checkout.
4. Run `recado subagent close NAME`. On a remote Machine, `close` closes the Rex window and cleans up the remote worktree, branch, and copied launch files.

`close` refuses to delete remote work when commits are unfetched, files are uncommitted, or the branch moved. It still closes the window and prints instructions to keep or discard the changes.

## Placement and resource limits

Run `recado subagent ls` to list open Subagents across this Machine and every configured SSH Machine.

Run `recado subagent place` to see each Machine's available capacity and which Machine Placement picks (or a `wait:` reason if none has room). Placement budgets 3 GB of RAM per Subagent, keeping a 15% memory reserve on each Machine.

On Linux Machines with a working `systemd` user manager, each Subagent runs with resource limits (macOS runs without limits):

- **Per Subagent:** 1024 tasks (threads) and a memory cap of 25% of the Machine's RAM (at least 3 GB).
- **Shared across all Subagents:** 2 GB of swap and a shared memory cap set at each launch (the lower of 60% of RAM and available memory minus the 15% reserve, never below current Subagent usage plus 3 GB).
- **Temporary directory:** each Subagent gets its own `TMPDIR` at `~/.cache/recado/tmp/<suffix>`, deleted on `recado subagent close`.
