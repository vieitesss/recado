# Subagents

A caller launches a Subagent in a Rex window, exchanges messages with it until
it reports, checks the work and closes it.

## Sub-features

- `sub-launch` opens a window and prints `name`, `window`, `block` and `report`.
- `sub-talk` delivers the Subagent's question to the caller and the reply back.
- `sub-report` sends `TASK COMPLETE` once the report file is written.
- `sub-wait` ends with reason `complete` or `idle`, or fails for a Subagent that exited without a report.
- `sub-check` prints the report, commits, diff stat and gate result.
- `sub-ls` lists open Subagents.
- `sub-close` closes the window and stops what it left running.
- `sub-refuse` fails a launch from outside Rex, or one whose agent does not start.

## How to get to it (user POV)

- Run `recado subagent launch` from a Rex terminal, with the brief on stdin.
- Run it from outside Rex with `--session NAME`.
- Run `recado subagent wait|check|ls|close`.
- The Subagent reports with the `recado send` and `recado ask` commands its brief gives it.

## Driving it with verify

Preconditions: a new run and `$v doctor`; `alice` and `bob` are not needed.
`$v caller boss` starts the run's own Rex server and, in a window of it, the
caller. `$v launch CALLER ITEM` has that caller run the launch with
`--host local --model stub/stub` in the run's git worktree; further flags go
after `ITEM`. `$v type`, `screen` and `wait` take a Subagent's name as the
window.

- **Launch to close.** Run this block once per cycle, with a new `item` each time:

```sh
item=${item:-first}
n=$(echo 'Say hello when asked.' | $v launch boss "$item" | jq -r .name)
rep=$(jq -r .report "/tmp/recado-verify-evidence/$(basename "$RV")/launch-$item.json")
$v wait "$n" 'stub-saw: You are a Subagent'
$v screen "$n" "$item-brief"
$v type "$n" "run: recado ask \"\$RECADO_MANAGER\" 'which colour for $item?'"
$v wait boss "which colour for $item?"
id=$($v run inbox --all --peek --as boss --json | jq -r '[.messages[] | select(.envelope.kind == "question")][-1].short')
$v type boss "run: recado reply $id 'blue for $item'"
$v wait "$n" "stub-saw: [recado] from boss · answer"
$v wait "$n" "blue for $item"
$v screen "$n" "$item-answer"
$v type "$n" "run: echo blue >$item && git add $item && git commit -qm $item && printf 'blue\n## Environment problems\nnone\n' >$rep && recado send \"\$RECADO_MANAGER\" --kind complete --meta item=$item --meta report=$rep 'TASK COMPLETE: $item done'"
$v wait boss "TASK COMPLETE: $item done"
$v screen boss "$item-report"
$v run subagent wait "$n"
$v run subagent ls
$v run subagent check "$n" -- test -f "$item"
$v procs "$n"
$v run subagent close "$n"
$v procs "$n"
$v rex session inspect run --json | jq -r '.windows[].label'
$v run subagent ls
```

`wait` prints `"reason":"complete"`, `check` shows the commit and `gate:
passed`, and the first `procs` lists one `pi`. After `close`, `procs` prints
nothing, no window has the Subagent's name and `ls` does not list it.

- **Follow-up.** After a `wait` that printed `message` `ID`, `$v run --as boss send "$n" 'more'`, have the Subagent send a second `TASK COMPLETE`, then `$v run subagent wait "$n" --after ID` prints the newer `message`.
- **Idle.** Write only the report (`run: echo r >REPORT`), then `$v run subagent wait "$n" --idle-seconds 3` prints `"reason":"idle"`.
- **Exited.** `$v type "$n" '/quit'`, then `$v run subagent wait "$n"` exits 1 with `exited without writing report`.
- **Failing gate.** `$v run subagent check "$n" -- false` exits 1 and names the gate log.
- **Another model.** `echo x | $v launch boss other --model opencode-go/other` exits 1 with `refusing pi with model` and `agent start failed`. `--harness claude` fails the same way. Close the window it leaves with `$v run subagent close WINDOW`, taking `WINDOW` from its stderr.
- **Another session, from inside Rex.** `n=$(echo x | $v launch boss far --session side | jq -r .name)` lists `side` in `$v rex ls`. Finish it as in the block above, but have the caller itself run `wait`, `check`, `ls` and `close`, one `$v type boss "run: recado subagent close $n"` at a time: `wait` prints `"reason":"complete"`, and `close` says `closed window` and leaves `$v procs "$n"` empty.
- **Outside Rex.** `echo x | $v run --as boss subagent launch --host local --item out --cwd "$RV/local/work/tree" --model stub/stub` exits 1 with `REX_BLOCK is not set`. Add `--session side` and it launches; `$v rex ls` lists `side`.
- **Proof.** The `screen` files, `launch-ITEM.json`, `records/`, `reports/` and `transcript.txt` in the evidence directory.

## Gotchas

- A brief never starts a `run:` turn: type into the Subagent's window.
- `close` after the Subagent exited says `cannot read the process tree` and stops nothing.
- A process detached with `&` and `disown` leaves the window's tree, so `close` does not stop it. `down` does.
- The memory cap warning is expected: a run cannot reach the user's systemd.
- A window of the run takes Rex key names in `key` (`enter`, `ctrl+c`), not tmux ones.
